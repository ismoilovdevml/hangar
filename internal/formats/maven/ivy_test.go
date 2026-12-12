package maven_test

import (
	"net/http"
	"testing"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/formats/maven"
)

// sbt plugins and Ivy-published modules use the Ivy layout
// (org/module/scala_2.12/sbt_1.0/version/ivys/ivy.xml, jars/, srcs/).
// A Maven repository with layout_policy permissive stores and serves
// them, with their checksum side files, and a proxy caches them from an
// Ivy repository such as repo.scala-sbt.org.
func TestIvyLayoutThroughPermissiveRepositories(t *testing.T) {
	f := newFixture(t)
	f.env.AddRepo(t, &core.Repository{Name: "sbt-plugins", Format: maven.Name, Type: core.RepoHosted,
		Config: core.RepoConfig{Hosted: &core.HostedConfig{WritePolicy: core.WriteAllowOnce},
			Format: map[string]any{"layout_policy": maven.LayoutPermissive}}})
	auth := user + ":" + pass
	base := "sbt-plugins/com.acme/sbt-dwh/scala_2.12/sbt_1.0/1.2.0/"
	ivy := `<ivy-module version="2.0"><info organisation="com.acme" module="sbt-dwh" revision="1.2.0"/></ivy-module>`
	f.want(f.do(http.MethodPut, base+"ivys/ivy.xml", auth, ivy), http.StatusCreated, "ivy.xml")
	f.want(f.do(http.MethodPut, base+"jars/sbt-dwh.jar", auth, "jar"), http.StatusCreated, "jar")
	sha := f.want(f.do(http.MethodGet, base+"ivys/ivy.xml.sha1", auth, ""), http.StatusOK, "ivy.xml.sha1").body
	f.want(f.do(http.MethodPut, base+"ivys/ivy.xml.sha1", auth, sha), http.StatusCreated, "ivy.xml.sha1 upload")
	if r := f.want(f.do(http.MethodGet, base+"ivys/ivy.xml", auth, ""), http.StatusOK, "read ivy.xml"); r.body != ivy {
		t.Fatalf("ivy.xml = %q", r.body)
	}
	f.want(f.do(http.MethodGet, base+"jars/sbt-dwh.jar", auth, ""), http.StatusOK, "read jar")

	// Strict repositories refuse the Ivy layout and say how to allow it.
	r := f.do(http.MethodPut, "releases/com.acme/x/1.0/ivys/ivy.xml", auth, ivy)
	if r.code != http.StatusBadRequest {
		t.Fatalf("strict repository took an Ivy file: %d", r.code)
	}

	// A proxy of an Ivy repository.
	rm := newRemote()
	plugin := "com.github.sbt/sbt-native-packager/scala_2.12/sbt_1.0/1.9.16/jars/sbt-native-packager.jar"
	rm.set(plugin, "plugin-jar")
	f.addProxy("sbt-plugin-releases", rm, core.ProxyConfig{}, map[string]any{"layout_policy": maven.LayoutPermissive})
	if r := f.want(f.do(http.MethodGet, "sbt-plugin-releases/"+plugin, auth, ""), http.StatusOK, "proxied plugin"); r.body != "plugin-jar" {
		t.Fatalf("proxied plugin = %q", r.body)
	}
	f.want(f.do(http.MethodGet, "sbt-plugin-releases/"+plugin, auth, ""), http.StatusOK, "cached plugin")
	if n := rm.count(plugin); n != 1 {
		t.Fatalf("plugin fetched %d times, want 1 (cached)", n)
	}
}
