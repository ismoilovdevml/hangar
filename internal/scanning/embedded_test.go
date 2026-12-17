package scanning_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/ismoilovdevml/hangar/internal/scanning/osv"
)

// A Maven fat jar's embedded artifacts (the "embedded" attribute) are
// checked too: a vulnerable library shaded into an assembly is a finding
// of the assembly, at "embedded in the jar".
func TestFatJarEmbeddedArtifactsAreScanned(t *testing.T) {
	e := newEnv(t)
	const log4j = "GHSA-jfh8-c2jp-5v3q"
	e.db.mu.Lock()
	e.db.affects["Maven/org.apache.logging.log4j:log4j-core@2.14.1"] = []string{log4j}
	e.db.vulns[log4j] = osv.Vuln{ID: log4j, Summary: "Remote code injection in Log4j", Modified: "2026-01-01T00:00:00Z",
		Aliases: []string{"CVE-2021-44228"}, Severity: []osv.Severity{{Type: "CVSS_V3", Score: critVector}},
		Affected: []osv.Affected{{Package: osv.Package{Name: "org.apache.logging.log4j:log4j-core", Ecosystem: "Maven"},
			Ranges: []osv.Range{{Type: "ECOSYSTEM", Events: []osv.Event{{Introduced: "2.0"}, {Fixed: "2.15.0"}}}}}}}
	e.db.mu.Unlock()

	store := e.seed.Store("jars", "fs", nil)
	repo := e.seed.Repo("maven-hosted", "maven", "hosted", store)
	jar := e.seed.Component(repo, "com.acme", "spark-etl-assembly_2.12", "1.4.0", time.Now(), 0, "alice")
	attrs, _ := json.Marshal(map[string]any{"embedded": []string{"org.apache.logging.log4j:log4j-core:2.14.1", "com.google.guava:guava:33.0.0-jre"}})
	e.exec(`UPDATE components SET attributes = $2 WHERE id = $1`, jar, attrs)

	res, err := e.svc.ScanComponent(context.Background(), jar)
	if err != nil {
		t.Fatal(err)
	}
	if res.Summary.Findings != 1 {
		t.Fatalf("scan of the fat jar = %+v", res.Summary)
	}
	f := e.finding(jar, log4j)
	if f.Package != "org.apache.logging.log4j:log4j-core" || f.Installed != "2.14.1" || f.Severity != "critical" ||
		f.FixedIn == nil || *f.FixedIn != "2.15.0" {
		t.Fatalf("embedded finding = %+v", f)
	}
}

// An MLflow run or model is checked through its pinned Python requirements
// (python_requirements): findings are the model's, at "required by the
// model", and the run itself is not looked up as a PyPI package.
func TestMLflowRequirementsAreScanned(t *testing.T) {
	e := newEnv(t)
	const urllib3 = "GHSA-q2q7-5pp4-w6pg"
	e.db.mu.Lock()
	e.db.affects["PyPI/urllib3@1.26.4"] = []string{urllib3}
	e.db.affects["PyPI/m-7f3a@"] = []string{"GHSA-never"} // must not be asked
	e.db.vulns[urllib3] = osv.Vuln{ID: urllib3, Summary: "Catastrophic backtracking in URL authority parser", Modified: "2026-01-01T00:00:00Z",
		Severity: []osv.Severity{{Type: "CVSS_V3", Score: critVector}},
		Affected: []osv.Affected{{Package: osv.Package{Name: "urllib3", Ecosystem: "PyPI"},
			Ranges: []osv.Range{{Type: "ECOSYSTEM", Events: []osv.Event{{Introduced: "0"}, {Fixed: "1.26.5"}}}}}}}
	e.db.mu.Unlock()

	store := e.seed.Store("models", "fs", nil)
	repo := e.seed.Repo("mlflow", "mlflow", "hosted", store)
	model := e.seed.Component(repo, "1", "m-7f3a", "", time.Now(), 0, "alice")
	attrs, _ := json.Marshal(map[string]any{"kind": "model", "python_requirements": []string{"mlflow==3.18.1", "urllib3==1.26.4"}})
	e.exec(`UPDATE components SET attributes = $2 WHERE id = $1`, model, attrs)

	res, err := e.svc.ScanComponent(context.Background(), model)
	if err != nil {
		t.Fatal(err)
	}
	if res.Summary.Findings != 1 {
		t.Fatalf("scan of the model = %+v", res.Summary)
	}
	f := e.finding(model, urllib3)
	if f.Package != "urllib3" || f.Installed != "1.26.4" || f.FixedIn == nil || *f.FixedIn != "1.26.5" || f.Location != "required by the model (requirements.txt)" {
		t.Fatalf("model finding = %+v", f)
	}
}
