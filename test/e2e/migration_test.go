//go:build e2e

package e2e

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Moving from JFrog Artifactory, Harbor and GitLab (docs/guides/migrate.md)
// with the real products: content is published to each with its own API or
// a real client, planned with hangar plan-migration, applied with hangar
// apply, copied by the planned import tasks, and read back from Hangar.
//
// Each source is optional (skipped without its URL):
//
//	HANGAR_E2E_ARTIFACTORY_URL/_USER/_PASSWORD  Artifactory OSS (Maven)
//	HANGAR_E2E_JCR_URL/_USER/_PASSWORD          JFrog Container Registry (Docker)
//	HANGAR_E2E_HARBOR_URL/_USER/_PASSWORD       Harbor
//	HANGAR_E2E_GITLAB_URL/_USER/_TOKEN          GitLab (a token with api scope)
//
// URLs are the products' base URLs (http://127.0.0.1:18082/artifactory,
// http://127.0.0.1:18084, http://127.0.0.1:18085); registries are reached
// over plain HTTP on the same host.

// migration runs plan-migration, apply and the planned import tasks.
type migration struct {
	t          *testing.T
	base, tok  string
	bin        string
	kind, src  string
	user, pass string
	sfx        string
	plan       string // repositories.yaml
	tasks      []map[string]any
}

func newMigration(t *testing.T, kind, src, user, pass string) *migration {
	t.Helper()
	var rb [3]byte
	_, _ = rand.Read(rb[:])
	return &migration{t: t, base: baseURL(t), tok: requireEnv(t, "HANGAR_E2E_TOKEN"), bin: requireEnv(t, "HANGAR_E2E_HANGAR_BIN"),
		kind: kind, src: src, user: user, pass: pass, sfx: hex.EncodeToString(rb[:])}
}

// run plans, applies and imports; wantRepos are Hangar names the plan must have.
func (m *migration) run(wantRepos ...string) {
	t := m.t
	t.Helper()
	out := filepath.Join(t.TempDir(), "plan")
	args := []string{"plan-migration", "--from", m.kind, "--url", m.src, "--password-stdin", "-o", out}
	if m.user != "" {
		args = append(args, "--username", m.user)
	}
	cmd := exec.Command(m.bin, args...)
	cmd.Stdin = strings.NewReader(m.pass)
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("plan-migration: %v\n%s", err, b)
	}
	t.Logf("plan-migration:\n%s", b)
	plan, _ := os.ReadFile(filepath.Join(out, "repositories.yaml"))
	m.plan = string(plan)
	for _, want := range wantRepos {
		if !strings.Contains(m.plan, "name: "+want+"\n") {
			t.Fatalf("repositories.yaml lacks %s:\n%s", want, plan)
		}
	}
	// Only this test's repositories: the source may hold other runs' too.
	var keep []string
	for _, doc := range strings.Split(m.plan, "\n---\n") {
		for _, want := range wantRepos {
			if strings.Contains(doc, "name: "+want+"\n") {
				keep = append(keep, doc)
			}
		}
	}
	mine := filepath.Join(out, "mine.yaml")
	_ = os.WriteFile(mine, []byte(strings.Join(keep, "\n---\n")), 0o600)
	apply := exec.Command(m.bin, "apply", "-f", mine, "--apply-set", m.kind+"-"+m.sfx)
	apply.Env = append(os.Environ(), "HANGAR_TOKEN="+m.tok, "HANGAR_URL="+m.base)
	if b, err := apply.CombinedOutput(); err != nil {
		t.Fatalf("apply: %v\n%s", err, b)
	}
	tb, _ := os.ReadFile(filepath.Join(out, "import-tasks.json"))
	var all []map[string]any
	if err := json.Unmarshal(tb, &all); err != nil {
		t.Fatal(err)
	}
	for _, tk := range all {
		cfg := tk["config"].(map[string]any)
		for _, want := range wantRepos {
			if cfg["repository"] == want {
				m.tasks = append(m.tasks, tk)
			}
		}
	}
	for _, tk := range m.tasks {
		m.importRun(tk)
	}
}

func (m *migration) importRun(tk map[string]any) {
	t := m.t
	t.Helper()
	cfg := tk["config"].(map[string]any)
	src := cfg["source"].(map[string]any)
	if _, token := src["token"]; token {
		src["token"] = m.pass
	} else {
		src["username"], src["password"] = m.user, m.pass
		if m.user == "" {
			src["username"] = "migrate"
		}
	}
	tk["name"] = fmt.Sprint(tk["name"]) + "-" + m.sfx
	code, body := npmE2EAPI(t, m.base, m.tok, http.MethodPost, "/api/v1/tasks", tk)
	if code != http.StatusCreated {
		t.Fatalf("create %s: %d %s", tk["name"], code, body)
	}
	var created struct{ ID string }
	_ = json.Unmarshal(body, &created)
	code, body = npmE2EAPI(t, m.base, m.tok, http.MethodPost, "/api/v1/tasks/"+created.ID+"/run", nil)
	if code >= 300 {
		t.Fatalf("run %s: %d %s", tk["name"], code, body)
	}
	var run struct{ ID string }
	_ = json.Unmarshal(body, &run)
	for deadline := time.Now().Add(5 * time.Minute); ; time.Sleep(2 * time.Second) {
		_, body = npmE2EAPI(t, m.base, m.tok, http.MethodGet, "/api/v1/tasks/"+created.ID+"/runs/"+run.ID, nil)
		var r struct{ Status, Message string }
		_ = json.Unmarshal(body, &r)
		if r.Status == "succeeded" {
			t.Logf("import %s: %s", cfg["repository"], r.Message)
			if strings.HasPrefix(r.Message, "0 imported") {
				_, log := npmE2EAPI(t, m.base, m.tok, http.MethodGet, "/api/v1/tasks/"+created.ID+"/runs/"+run.ID+"/log", nil)
				t.Fatalf("nothing imported into %s:\n%s", cfg["repository"], log)
			}
			return
		}
		if r.Status == "failed" || r.Status == "cancelled" || time.Now().After(deadline) {
			_, log := npmE2EAPI(t, m.base, m.tok, http.MethodGet, "/api/v1/tasks/"+created.ID+"/runs/"+run.ID+"/log", nil)
			t.Fatalf("import into %s: %s\n%s", cfg["repository"], body, log)
		}
	}
}

// fetch reads a file of a Hangar repository.
func (m *migration) fetch(repo, path string) []byte {
	m.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, m.base+"/repository/"+repo+"/"+path, nil)
	req.Header.Set("Authorization", "Bearer "+m.tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		m.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		m.t.Fatalf("GET %s/%s: %d %s", repo, path, resp.StatusCode, b)
	}
	return b
}

// sourceDo calls a source's API; auth sets the credentials.
func sourceDo(t *testing.T, method, u string, auth func(*http.Request), body io.Reader, contentType string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, u, body)
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	auth(req)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, u, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func jsonBody(v any) io.Reader {
	b, _ := json.Marshal(v)
	return bytes.NewReader(b)
}

// craneE2E runs crane with its own Docker config (logins).
type craneE2E struct {
	t   *testing.T
	bin string
	env []string
}

func newCrane(t *testing.T) *craneE2E {
	return &craneE2E{t: t, bin: requireTool(t, "crane"), env: append(os.Environ(), "DOCKER_CONFIG="+t.TempDir())}
}

func (c *craneE2E) run(args ...string) string {
	c.t.Helper()
	cmd := exec.Command(c.bin, args...)
	cmd.Env = c.env
	b, err := cmd.CombinedOutput()
	if err != nil {
		c.t.Fatalf("crane %s: %v\n%s", strings.Join(args, " "), err, b)
	}
	return strings.TrimSpace(string(b))
}

func (c *craneE2E) login(host, user, pass string) {
	c.t.Helper()
	cmd := exec.Command(c.bin, "auth", "login", host, "-u", user, "--password-stdin")
	cmd.Env, cmd.Stdin = c.env, strings.NewReader(pass)
	if b, err := cmd.CombinedOutput(); err != nil {
		c.t.Fatalf("crane auth login %s: %v\n%s", host, err, b)
	}
}

// push writes a one-layer image holding text and returns its digest.
func (c *craneE2E) push(ref, text string) string {
	c.t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	_ = tw.WriteHeader(&tar.Header{Name: "hello.txt", Mode: 0o644, Size: int64(len(text)), ModTime: time.Unix(0, 0)})
	_, _ = tw.Write([]byte(text))
	_ = tw.Close()
	layer := filepath.Join(c.t.TempDir(), "layer.tar")
	_ = os.WriteFile(layer, buf.Bytes(), 0o600)
	c.run("append", "--insecure", "-f", layer, "-t", ref)
	return c.run("digest", "--insecure", ref)
}

func hostOf(t *testing.T, raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u.Host
}

// artifactoryRepos merges repositories into an Artifactory's configuration
// (PATCH /api/system/configuration, also in the free editions).
func artifactoryRepos(t *testing.T, src string, auth func(*http.Request), yaml string) {
	t.Helper()
	if code, b := sourceDo(t, http.MethodPatch, src+"/api/system/configuration", auth, strings.NewReader(yaml), "application/yaml"); code >= 300 {
		t.Fatalf("configure repositories: %d %s", code, b)
	}
}

func TestArtifactoryMigration(t *testing.T) {
	src := os.Getenv("HANGAR_E2E_ARTIFACTORY_URL")
	if src == "" {
		t.Skip("no Artifactory configured: set HANGAR_E2E_ARTIFACTORY_URL (http://host:8082/artifactory), _USER and _PASSWORD")
	}
	user, pass := requireEnvs(t, "HANGAR_E2E_ARTIFACTORY_USER", "HANGAR_E2E_ARTIFACTORY_PASSWORD")
	m := newMigration(t, "artifactory", src, user, pass)
	basic := func(r *http.Request) { r.SetBasicAuth(user, pass) }
	local, remote, virtual := "libs-release-local-"+m.sfx, "maven-central-"+m.sfx, "libs-release-"+m.sfx
	// The configuration YAML: the repositories REST API is Pro only.
	artifactoryRepos(t, src, basic, "localRepositories:\n  "+local+":\n    type: maven\n"+
		"remoteRepositories:\n  "+remote+":\n    type: maven\n    url: https://repo1.maven.org/maven2/\n"+
		"virtualRepositories:\n  "+virtual+":\n    type: maven\n    repositories:\n      - "+local+"\n      - "+remote+
		"\n    defaultDeploymentRepo: "+local+"\n")
	dir := "com/acme/moved/" + m.sfx + "/1.0.0/"
	jar := []byte("PK jar bytes " + m.sfx)
	pom := "<project><modelVersion>4.0.0</modelVersion><groupId>com.acme.moved</groupId><artifactId>" + m.sfx +
		"</artifactId><version>1.0.0</version></project>"
	for name, body := range map[string][]byte{m.sfx + "-1.0.0.jar": jar, m.sfx + "-1.0.0.pom": []byte(pom)} {
		if code, b := sourceDo(t, http.MethodPut, src+"/"+local+"/"+dir+name, basic, bytes.NewReader(body), ""); code >= 300 {
			t.Fatalf("deploy %s: %d %s", name, code, b)
		}
	}
	// Artifactory writes maven-metadata.xml after the deploy; an import finds
	// artifacts by it, as on a repository in use.
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(time.Second) {
		code, _ := sourceDo(t, http.MethodGet, src+"/"+local+"/com/acme/moved/"+m.sfx+"/", basic, nil, "")
		_, b := sourceDo(t, http.MethodGet, src+"/"+local+"/com/acme/moved/"+m.sfx+"/", basic, nil, "")
		if code == http.StatusOK && bytes.Contains(b, []byte("maven-metadata.xml")) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Artifactory wrote no maven-metadata.xml: %s", b)
		}
	}
	// The free editions do not show a virtual repository's members: it is
	// skipped (Pro plans it as a group).
	m.run(hangarName(local), hangarName(remote))
	if !strings.Contains(m.plan, "remote_url: https://repo1.maven.org/maven2/") {
		t.Fatalf("plan lacks the remote's URL")
	}
	if got := m.fetch(hangarName(local), dir+m.sfx+"-1.0.0.jar"); !bytes.Equal(got, jar) {
		t.Fatalf("jar from Hangar = %q", got)
	}
	if got := m.fetch(hangarName(local), dir+m.sfx+"-1.0.0.pom"); string(got) != pom {
		t.Fatalf("pom from Hangar = %q", got)
	}
	// The planned proxy reads Maven Central.
	if got := m.fetch(hangarName(remote), "junit/junit/4.13.2/junit-4.13.2.pom"); !bytes.Contains(got, []byte("<artifactId>junit</artifactId>")) {
		t.Fatalf("junit pom through the planned proxy: %.200s", got)
	}
	_ = virtual
}

func TestJFrogContainerRegistryMigration(t *testing.T) {
	src := os.Getenv("HANGAR_E2E_JCR_URL")
	if src == "" {
		t.Skip("no JFrog Container Registry configured: set HANGAR_E2E_JCR_URL (http://host:8082/artifactory), _USER and _PASSWORD")
	}
	user, pass := requireEnvs(t, "HANGAR_E2E_JCR_USER", "HANGAR_E2E_JCR_PASSWORD")
	m := newMigration(t, "artifactory", src, user, pass)
	basic := func(r *http.Request) { r.SetBasicAuth(user, pass) }
	local := "docker-local-" + m.sfx
	artifactoryRepos(t, src, basic, "localRepositories:\n  "+local+":\n    type: docker\n")
	cr := newCrane(t)
	host := hostOf(t, src)
	cr.login(host, user, pass)
	want := cr.push(host+"/"+local+"/team/app:1.0", "from jcr "+m.sfx)
	m.run(hangarName(local))
	hh := hostOf(t, m.base)
	cr.login(hh, requireEnv(t, "HANGAR_E2E_USER"), requireEnv(t, "HANGAR_E2E_PASSWORD"))
	if got := cr.run("digest", "--insecure", hh+"/"+hangarName(local)+"/team/app:1.0"); got != want {
		t.Fatalf("image digest in Hangar %s, in JCR %s", got, want)
	}
}

func TestHarborMigration(t *testing.T) {
	src := os.Getenv("HANGAR_E2E_HARBOR_URL")
	if src == "" {
		t.Skip("no Harbor configured: set HANGAR_E2E_HARBOR_URL, _USER and _PASSWORD")
	}
	user, pass := requireEnvs(t, "HANGAR_E2E_HARBOR_USER", "HANGAR_E2E_HARBOR_PASSWORD")
	m := newMigration(t, "harbor", src, user, pass)
	basic := func(r *http.Request) { r.SetBasicAuth(user, pass) }
	project := "team-" + m.sfx
	if code, b := sourceDo(t, http.MethodPost, src+"/api/v2.0/projects", basic,
		jsonBody(map[string]any{"project_name": project, "metadata": map[string]string{"public": "false"}}), "application/json"); code >= 300 {
		t.Fatalf("create project: %d %s", code, b)
	}
	cr := newCrane(t)
	host := hostOf(t, src)
	cr.login(host, user, pass)
	want := cr.push(host+"/"+project+"/api:2.1", "from harbor "+m.sfx)
	wantDeep := cr.push(host+"/"+project+"/tools/cli:1", "deep "+m.sfx)
	m.run(project)
	hh := hostOf(t, m.base)
	cr.login(hh, requireEnv(t, "HANGAR_E2E_USER"), requireEnv(t, "HANGAR_E2E_PASSWORD"))
	if got := cr.run("digest", "--insecure", hh+"/"+project+"/api:2.1"); got != want {
		t.Fatalf("api digest in Hangar %s, in Harbor %s", got, want)
	}
	if got := cr.run("digest", "--insecure", hh+"/"+project+"/tools/cli:1"); got != wantDeep {
		t.Fatalf("tools/cli digest in Hangar %s, in Harbor %s", got, wantDeep)
	}
}

func TestGitLabMigration(t *testing.T) {
	src := os.Getenv("HANGAR_E2E_GITLAB_URL")
	if src == "" {
		t.Skip("no GitLab configured: set HANGAR_E2E_GITLAB_URL, _USER and _TOKEN (api scope)")
	}
	user, token := requireEnvs(t, "HANGAR_E2E_GITLAB_USER", "HANGAR_E2E_GITLAB_TOKEN")
	m := newMigration(t, "gitlab", src, user, token)
	priv := func(r *http.Request) { r.Header.Set("PRIVATE-TOKEN", token) }
	basic := func(r *http.Request) { r.SetBasicAuth(user, token) }
	code, b := sourceDo(t, http.MethodPost, src+"/api/v4/projects", priv,
		jsonBody(map[string]any{"name": "svc-" + m.sfx, "visibility": "private"}), "application/json")
	if code != http.StatusCreated {
		t.Fatalf("create project: %d %s", code, b)
	}
	var proj struct {
		ID                int    `json:"id"`
		PathWithNamespace string `json:"path_with_namespace"`
	}
	_ = json.Unmarshal(b, &proj)
	api := fmt.Sprintf("%s/api/v4/projects/%d/packages", src, proj.ID)
	prefix := hangarName(proj.PathWithNamespace)

	// npm, with the npm client.
	npm := requireTool(t, "npm")
	home := t.TempDir()
	su, _ := url.Parse(api)
	rc := "fund=false\nupdate-notifier=false\naudit=false\n//" + su.Host + su.Path + "/npm/:_authToken=" + token + "\n"
	hu, _ := url.Parse(m.base)
	rc += "//" + hu.Host + hu.Path + "/repository/" + prefix + "-npm/:_authToken=" + m.tok + "\n"
	_ = os.WriteFile(filepath.Join(home, ".npmrc"), []byte(rc), 0o600)
	env := []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "CI=true", "npm_config_userconfig=" + filepath.Join(home, ".npmrc"), "npm_config_cache=" + t.TempDir()}
	pkgName := "@acme/gl-" + m.sfx
	pkg := t.TempDir()
	npmE2EWriteJSON(t, filepath.Join(pkg, "package.json"), map[string]any{"name": pkgName, "version": "1.2.0", "main": "index.js"})
	_ = os.WriteFile(filepath.Join(pkg, "index.js"), []byte("module.exports = 'from gitlab';\n"), 0o600)
	npmE2EMust(t, pkg, env, npm, "publish", "--registry", api+"/npm/")

	// Maven, with mvn deploy (which also writes maven-metadata.xml, the
	// version list an import reads), authenticated as GitLab documents.
	mvn := requireTool(t, "mvn")
	mvnDir := "com/acme/gl/lib-" + m.sfx + "/2.0.0/"
	jar := []byte("PK gitlab jar " + m.sfx)
	work := t.TempDir()
	_ = os.WriteFile(filepath.Join(work, "lib.jar"), jar, 0o600)
	settings := `<settings><servers><server><id>gitlab</id><configuration><httpHeaders><property><name>Private-Token</name><value>` +
		token + `</value></property></httpHeaders></configuration></server></servers></settings>`
	_ = os.WriteFile(filepath.Join(work, "settings.xml"), []byte(settings), 0o600)
	deploy := exec.Command(mvn, "-B", "-q", "-s", filepath.Join(work, "settings.xml"), "-Dmaven.repo.local="+filepath.Join(work, "m2"),
		"org.apache.maven.plugins:maven-deploy-plugin:3.1.4:deploy-file", "-Dfile="+filepath.Join(work, "lib.jar"),
		"-DgroupId=com.acme.gl", "-DartifactId=lib-"+m.sfx, "-Dversion=2.0.0", "-Dpackaging=jar",
		"-DrepositoryId=gitlab", "-Durl="+api+"/maven")
	deploy.Dir = work
	if out, err := deploy.CombinedOutput(); err != nil {
		t.Fatalf("mvn deploy: %v\n%s", err, out)
	}
	bin := []byte("generic tool " + m.sfx)
	if code, b := sourceDo(t, http.MethodPut, api+"/generic/tool/3.1.0/tool-linux-amd64", priv, bytes.NewReader(bin), ""); code >= 300 {
		t.Fatalf("generic: %d %s", code, b)
	}

	// PyPI, with uv publish (twine's upload protocol).
	uv := requireTool(t, "uv")
	wheelName := "gl_" + m.sfx
	wheel, wheelFile := buildWheel(t, wheelName, "0.4.0")
	dist := t.TempDir()
	_ = os.WriteFile(filepath.Join(dist, wheelFile), wheel, 0o600)
	publish := exec.Command(uv, "publish", "--publish-url", api+"/pypi", "--username", user, "--password", token, filepath.Join(dist, wheelFile))
	publish.Env = append(os.Environ(), "UV_CACHE_DIR="+t.TempDir())
	if out, err := publish.CombinedOutput(); err != nil {
		t.Fatalf("uv publish: %v\n%s", err, out)
	}

	// Helm, with the helm client packaging the chart.
	helm := requireTool(t, "helm")
	chartDir := t.TempDir()
	chartName := "glchart-" + m.sfx
	if out, err := exec.Command(helm, "create", filepath.Join(chartDir, chartName)).CombinedOutput(); err != nil {
		t.Fatalf("helm create: %v %s", err, out)
	}
	if out, err := exec.Command(helm, "package", filepath.Join(chartDir, chartName), "-d", chartDir).CombinedOutput(); err != nil {
		t.Fatalf("helm package: %v %s", err, out)
	}
	tgz, _ := os.ReadFile(filepath.Join(chartDir, chartName+"-0.1.0.tgz"))
	var hform bytes.Buffer
	hw := multipart.NewWriter(&hform)
	cw, _ := hw.CreateFormFile("chart", chartName+"-0.1.0.tgz")
	_, _ = cw.Write(tgz)
	_ = hw.Close()
	if code, b := sourceDo(t, http.MethodPost, api+"/helm/api/stable/charts", basic, &hform, hw.FormDataContentType()); code >= 300 {
		t.Fatalf("helm: %d %s", code, b)
	}

	// Container images.
	var regs []struct {
		Location string `json:"location"`
	}
	cr := newCrane(t)
	registry := os.Getenv("HANGAR_E2E_GITLAB_REGISTRY") // host:port of GitLab's registry
	var digest string
	if registry != "" {
		cr.login(registry, user, token)
		digest = cr.push(registry+"/"+proj.PathWithNamespace+"/worker:5", "from gitlab "+m.sfx)
		_, b := sourceDo(t, http.MethodGet, fmt.Sprintf("%s/api/v4/projects/%d/registry/repositories", src, proj.ID), priv, nil, "")
		_ = json.Unmarshal(b, &regs)
	}

	// GitLab processes some uploads in the background (npm, helm metadata).
	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(3 * time.Second) {
		_, b := sourceDo(t, http.MethodGet, api+"?per_page=100", priv, nil, "")
		var pkgs []struct{ Status, PackageType string }
		_ = json.Unmarshal(b, &pkgs)
		ready := 0
		for _, p := range pkgs {
			if p.Status == "default" {
				ready++
			}
		}
		if ready >= 5 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("GitLab packages not ready: %s", b)
		}
	}

	want := []string{prefix + "-npm", prefix + "-maven", prefix + "-raw", prefix + "-pypi", prefix + "-helm"}
	if registry != "" {
		want = append(want, prefix+"-docker")
	}
	m.run(want...)

	project := t.TempDir()
	npmE2EWriteJSON(t, filepath.Join(project, "package.json"), map[string]any{"name": "consumer", "version": "1.0.0", "private": true})
	npmE2EMust(t, project, env, npm, "install", pkgName+"@1.2.0", "--registry", m.base+"/repository/"+prefix+"-npm/")
	if got, err := os.ReadFile(filepath.Join(project, "node_modules", "@acme", "gl-"+m.sfx, "index.js")); err != nil || !strings.Contains(string(got), "from gitlab") {
		t.Fatalf("npm package from Hangar: %v %s", err, got)
	}
	if got := m.fetch(prefix+"-maven", mvnDir+"lib-"+m.sfx+"-2.0.0.jar"); !bytes.Equal(got, jar) {
		t.Fatalf("jar from Hangar = %q", got)
	}
	if got := m.fetch(prefix+"-raw", "tool/3.1.0/tool-linux-amd64"); !bytes.Equal(got, bin) {
		t.Fatalf("generic file from Hangar = %q", got)
	}
	if got := m.fetch(prefix+"-pypi", "simple/"+strings.ReplaceAll(wheelName, "_", "-")+"/"); !strings.Contains(string(got), wheelFile) {
		t.Fatalf("simple index in Hangar lacks %s:\n%s", wheelFile, got)
	}
	if got := m.fetch(prefix+"-helm", "index.yaml"); !strings.Contains(string(got), chartName) {
		t.Fatalf("index.yaml in Hangar lacks %s:\n%s", chartName, got)
	}
	if registry != "" {
		hh := hostOf(t, m.base)
		cr.login(hh, requireEnv(t, "HANGAR_E2E_USER"), requireEnv(t, "HANGAR_E2E_PASSWORD"))
		// The namespace goes, the project stays: root/svc-x/worker is svc-x/worker.
		image := strings.TrimPrefix(proj.PathWithNamespace, strings.SplitN(proj.PathWithNamespace, "/", 2)[0]+"/")
		if got := cr.run("digest", "--insecure", hh+"/"+prefix+"-docker/"+image+"/worker:5"); got != digest {
			t.Fatalf("image digest in Hangar %s, in GitLab %s (%+v)", got, digest, regs)
		}
	}
}

// buildWheel writes a pure-Python wheel and returns it with its file name.
func buildWheel(t *testing.T, name, version string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	dist := name + "-" + version + ".dist-info/"
	files := map[string]string{
		name + "/__init__.py": "VALUE = 'from gitlab'\n",
		dist + "METADATA":     "Metadata-Version: 2.1\nName: " + name + "\nVersion: " + version + "\n",
		dist + "WHEEL":        "Wheel-Version: 1.0\nGenerator: hangar-e2e\nRoot-Is-Purelib: true\nTag: py3-none-any\n",
	}
	var record strings.Builder
	for _, p := range []string{name + "/__init__.py", dist + "METADATA", dist + "WHEEL"} {
		w, _ := zw.Create(p)
		_, _ = w.Write([]byte(files[p]))
		record.WriteString(p + ",,\n")
	}
	record.WriteString(dist + "RECORD,,\n")
	w, _ := zw.Create(dist + "RECORD")
	_, _ = w.Write([]byte(record.String()))
	_ = zw.Close()
	return buf.Bytes(), name + "-" + version + "-py3-none-any.whl"
}
