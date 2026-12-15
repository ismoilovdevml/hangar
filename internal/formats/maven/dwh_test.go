package maven_test

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/formats/maven"
)

// A group with a write member takes deploys for it, on write to the group
// and to the member; reads through the group see them at once.
func TestGroupDeploysToItsWriteMember(t *testing.T) {
	f := newFixture(t)
	f.repo["all"] = f.env.AddRepo(t, &core.Repository{Name: "all", Format: maven.Name, Type: core.RepoGroup,
		Config: core.RepoConfig{Group: &core.GroupConfig{Members: []string{"releases", "snapshots"}, WriteMember: "releases"}}})
	auth := user + ":" + pass
	base := "all/com/acme/etl_2.13/1.0.0/etl_2.13-1.0.0"
	f.want(f.do(http.MethodPut, base+".jar", auth, "jar"), http.StatusCreated, "deploy through the group")
	if _, err := f.env.Components.GetAsset(t.Context(), f.repo["releases"].ID, "com/acme/etl_2.13/1.0.0/etl_2.13-1.0.0.jar"); err != nil {
		t.Fatalf("not stored in the write member: %v", err)
	}
	if r := f.want(f.do(http.MethodGet, base+".jar", auth, ""), http.StatusOK, "read through the group"); r.body != "jar" {
		t.Fatalf("group read %q", r.body)
	}

	// Write on the group alone is not enough.
	f.env.Auth.AddUser("groupie", "g")
	f.env.AuthZ.Grant("groupie", "repo:all:read", "repo:all:write")
	f.want(f.do(http.MethodPut, "all/com/acme/etl_2.13/1.0.1/etl_2.13-1.0.1.jar", "groupie:g", "jar"), http.StatusForbidden, "no write on the member")

	// A group without a write member stays read-only.
	f.addGroup("ro", "releases")
	f.want(f.do(http.MethodPut, "ro/com/acme/x/1.0/x-1.0.jar", auth, "jar"), http.StatusMethodNotAllowed, "read-only group")
}

// snapshot_builds_kept keeps the newest builds of each SNAPSHOT version;
// deploying a build deletes the files of older builds beyond the limit.
func TestSnapshotBuildsKept(t *testing.T) {
	f := newFixture(t)
	f.env.AddRepo(t, &core.Repository{Name: "nightly", Format: maven.Name, Type: core.RepoHosted,
		Config: core.RepoConfig{Hosted: &core.HostedConfig{WritePolicy: core.WriteAllow},
			Format: map[string]any{"version_policy": maven.PolicySnapshot, "snapshot_builds_kept": 2}}})
	f.env.AuthZ.Grant("system", "repo:*:delete", "repo:*:read")
	auth := user + ":" + pass
	dir := "nightly/com/acme/spark-job/1.4.0-SNAPSHOT/"
	for b := 1; b <= 4; b++ {
		v := fmt.Sprintf("1.4.0-20261201.1000%02d-%d", b, b)
		f.want(f.do(http.MethodPut, dir+"spark-job-"+v+".jar", auth, "jar"+v), http.StatusCreated, "jar "+v)
		f.want(f.do(http.MethodPut, dir+"spark-job-"+v+".pom", auth, "<project/>"), http.StatusCreated, "pom "+v)
	}
	for b := 1; b <= 4; b++ {
		v := fmt.Sprintf("1.4.0-20261201.1000%02d-%d", b, b)
		code := f.do(http.MethodGet, dir+"spark-job-"+v+".jar", auth, "").code
		if want := map[bool]int{true: http.StatusOK, false: http.StatusNotFound}[b >= 3]; code != want {
			t.Errorf("build %d: %d, want %d", b, code, want)
		}
	}
	meta := f.want(f.do(http.MethodGet, dir+"maven-metadata.xml", auth, ""), http.StatusOK, "metadata").body
	if !strings.Contains(meta, "<buildNumber>4</buildNumber>") || strings.Contains(meta, "-1</value>") {
		t.Fatalf("metadata after pruning:\n%s", meta)
	}

	// Not on proxies and groups, and within bounds.
	for _, bad := range []*core.Repository{
		{Name: "p", Format: maven.Name, Type: core.RepoProxy, Config: core.RepoConfig{Proxy: &core.ProxyConfig{RemoteURL: "https://x"}, Format: map[string]any{"snapshot_builds_kept": 3}}},
		{Name: "h", Format: maven.Name, Type: core.RepoHosted, Config: core.RepoConfig{Format: map[string]any{"snapshot_builds_kept": -1}}},
	} {
		if err := maven.New().Validate(bad); err == nil {
			t.Errorf("%s accepted snapshot_builds_kept", bad.Name)
		}
	}
}

// fatJar is a jar holding the pom.properties of its own coordinates and of
// two shaded libraries.
func fatJar(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name, body string) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(w, body)
	}
	add("META-INF/maven/com.acme/etl_2.12/pom.properties", "groupId=com.acme\nartifactId=etl_2.12\nversion=1.0.0\n")
	add("META-INF/maven/org.apache.logging.log4j/log4j-core/pom.properties", "#Created by Maven\nversion=2.14.1\ngroupId=org.apache.logging.log4j\nartifactId=log4j-core\n")
	add("META-INF/maven/com.google.guava/guava/pom.properties", "artifactId=guava\ngroupId=com.google.guava\nversion=33.0.0-jre\n")
	add("org/apache/logging/log4j/core/Logger.class", "bytes")
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// A deployed jar records the artifacts shaded into it, not itself.
func TestFatJarRecordsEmbeddedArtifacts(t *testing.T) {
	f := newFixture(t)
	f.want(f.do(http.MethodPut, "releases/com/acme/etl_2.12/1.0.0/etl_2.12-1.0.0.jar", user+":"+pass, string(fatJar(t))), http.StatusCreated, "deploy")
	c, err := f.env.Components.GetComponent(t.Context(), f.repo["releases"].ID, "com.acme", "etl_2.12", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprint(c.Attributes[maven.AttrEmbedded])
	if got != "[com.google.guava:guava:33.0.0-jre org.apache.logging.log4j:log4j-core:2.14.1]" {
		t.Fatalf("embedded = %s", got)
	}
}

// A fat jar cached by a proxy records what it carries too.
func TestProxiedFatJarRecordsEmbeddedArtifacts(t *testing.T) {
	f := newFixture(t)
	rm := newRemote()
	rm.set("com/acme/etl_2.12/1.0.0/etl_2.12-1.0.0.jar", string(fatJar(t)))
	f.addProxy("upstream", rm, core.ProxyConfig{}, nil)
	f.getVerified("upstream/com/acme/etl_2.12/1.0.0/etl_2.12-1.0.0.jar", user+":"+pass)
	c, err := f.env.Components.GetComponent(t.Context(), f.repo["upstream"].ID, "com.acme", "etl_2.12", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(c.Attributes[maven.AttrEmbedded]); got != "[com.google.guava:guava:33.0.0-jre org.apache.logging.log4j:log4j-core:2.14.1]" {
		t.Fatalf("embedded = %s", got)
	}
}

// snapshot_max_age_days deletes old builds but always keeps the newest.
func TestSnapshotMaxAge(t *testing.T) {
	f := newFixture(t)
	f.env.AddRepo(t, &core.Repository{Name: "nightly", Format: maven.Name, Type: core.RepoHosted,
		Config: core.RepoConfig{Hosted: &core.HostedConfig{WritePolicy: core.WriteAllow},
			Format: map[string]any{"version_policy": maven.PolicySnapshot, "snapshot_max_age_days": 30}}})
	f.env.AuthZ.Grant("system", "repo:*:delete", "repo:*:read")
	auth := user + ":" + pass
	dir := "nightly/com/acme/job/2.0-SNAPSHOT/"
	recent := time.Now().UTC().Add(-time.Hour).Format("20060102.150405")
	builds := []string{"20200101.100000-1", "20200102.100000-2", recent + "-3"}
	for _, b := range builds {
		f.want(f.do(http.MethodPut, dir+"job-2.0-"+b+".jar", auth, "jar"+b), http.StatusCreated, "deploy "+b)
	}
	for i, b := range builds {
		want := map[bool]int{true: http.StatusOK, false: http.StatusNotFound}[i == 2]
		if code := f.do(http.MethodGet, dir+"job-2.0-"+b+".jar", auth, "").code; code != want {
			t.Errorf("build %s: %d, want %d", b, code, want)
		}
	}
	// Only old builds: the newest stays.
	dir2 := "nightly/com/acme/old/1.0-SNAPSHOT/"
	for _, b := range []string{"20200101.100000-1", "20200102.100000-2"} {
		f.want(f.do(http.MethodPut, dir2+"old-1.0-"+b+".jar", auth, "jar"+b), http.StatusCreated, "deploy old "+b)
	}
	if code := f.do(http.MethodGet, dir2+"old-1.0-20200102.100000-2.jar", auth, "").code; code != http.StatusOK {
		t.Fatalf("the newest build was deleted: %d", code)
	}
}

// snapshot_remove_on_release drops 1.4.0-SNAPSHOT once 1.4.0 is deployed
// by someone who may write to the snapshot repository.
func TestSnapshotRemovedOnRelease(t *testing.T) {
	f := newFixture(t)
	snaps := f.env.AddRepo(t, &core.Repository{Name: "nightly", Format: maven.Name, Type: core.RepoHosted,
		Config: core.RepoConfig{Hosted: &core.HostedConfig{WritePolicy: core.WriteAllow},
			Format: map[string]any{"version_policy": maven.PolicySnapshot, "snapshot_remove_on_release": true}}})
	f.env.AuthZ.Grant("system", "repo:*:delete", "repo:*:read")
	auth := user + ":" + pass
	f.want(f.do(http.MethodPut, "nightly/com/acme/etl/1.4.0-SNAPSHOT/etl-1.4.0-20261201.100000-1.jar", auth, "snap"), http.StatusCreated, "snapshot")
	f.want(f.do(http.MethodPut, "nightly/com/acme/etl/1.5.0-SNAPSHOT/etl-1.5.0-20261201.100000-1.jar", auth, "next"), http.StatusCreated, "next snapshot")
	f.want(f.do(http.MethodPut, "releases/com/acme/etl/1.4.0/etl-1.4.0.pom", auth, "<project/>"), http.StatusCreated, "release pom")
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, err := f.env.Components.GetComponent(t.Context(), snaps.ID, "com.acme", "etl", "1.4.0-SNAPSHOT")
		if errors.Is(err, core.ErrNotFound) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("1.4.0-SNAPSHOT still there after the release: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := f.env.Components.GetComponent(t.Context(), snaps.ID, "com.acme", "etl", "1.5.0-SNAPSHOT"); err != nil {
		t.Fatalf("another SNAPSHOT went too: %v", err)
	}

	// A release deployed by someone who cannot write to nightly (here into
	// a sandbox) leaves nightly's snapshots alone.
	f.env.AddRepo(t, &core.Repository{Name: "sandbox", Format: maven.Name, Type: core.RepoHosted,
		Config: core.RepoConfig{Hosted: &core.HostedConfig{WritePolicy: core.WriteAllow}}})
	f.env.Auth.AddUser("outsider", "o")
	f.env.AuthZ.Grant("outsider", "repo:sandbox:read", "repo:sandbox:write")
	f.want(f.do(http.MethodPut, "sandbox/com/acme/etl/1.5.0/etl-1.5.0.pom", "outsider:o", "<project/>"), http.StatusCreated, "sandbox pom")
	time.Sleep(300 * time.Millisecond)
	if _, err := f.env.Components.GetComponent(t.Context(), snaps.ID, "com.acme", "etl", "1.5.0-SNAPSHOT"); err != nil {
		t.Fatalf("a sandbox release removed nightly's SNAPSHOT: %v", err)
	}
}
