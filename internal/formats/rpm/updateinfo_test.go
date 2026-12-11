package rpm_test

import (
	"net/http"
	"strings"
	"testing"
)

func advisories(ids ...string) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n<updates>\n")
	for _, id := range ids {
		b.WriteString(`  <update from="security@example.org" status="final" type="security" version="2">` +
			"\n    <id>" + id + "</id>\n    <title>Important: fix</title>\n    <severity>Important</severity>\n" +
			`    <pkglist><collection short="x"><name>x</name><package name="remote" version="1" release="2.el9" epoch="0" arch="x86_64"><filename>remote-1-2.el9.x86_64.rpm</filename></package></collection></pkglist>` +
			"\n  </update>\n")
	}
	b.WriteString("</updates>\n")
	return b.String()
}

// Advisories: a hosted repository takes an updateinfo.xml and lists it in
// its repomd.xml; a group merges its hosted members' and its proxy
// members' (from the remote's verified repomd.xml), first member wins per
// advisory id, so dnf update --security works through the group.
func TestUpdateinfo(t *testing.T) {
	f := newFixture(t)
	remote, key := remoteRepo(t, f)
	if rec := f.do(t, http.MethodPut, "/repository/rpm-hosted/updateinfo.xml", strings.NewReader(advisories("RLSA-2026:1", "RLSA-2026:2"))); rec.Code != http.StatusCreated {
		t.Fatalf("PUT updateinfo.xml = %d %s", rec.Code, rec.Body)
	}
	if !strings.Contains(string(f.get(t, "/repository/rpm-hosted/repodata/repomd.xml")), `<data type="updateinfo">`) {
		t.Fatal("hosted repomd.xml lists no updateinfo")
	}
	mixedGroup(t, f, remote, []any{key})
	local := advisories("RLSA-2026:2", "ACME-2026:7")
	if rec := f.do(t, http.MethodPut, "/repository/rpm-local/updateinfo.xml", strings.NewReader(local)); rec.Code != http.StatusCreated {
		t.Fatalf("PUT local updateinfo.xml = %d %s", rec.Code, rec.Body)
	}
	repodata(t, f, "rpm-mixed", "") // the group's signature still verifies, with every document
	doc := groupDoc(t, f, "updateinfo")
	for _, id := range []string{"RLSA-2026:1", "RLSA-2026:2", "ACME-2026:7"} {
		if strings.Count(doc, "<id>"+id+"</id>") != 1 {
			t.Errorf("group updateinfo lists %s %d times, want once:\n%s", id, strings.Count(doc, "<id>"+id+"</id>"), doc)
		}
	}
	if !strings.Contains(doc, `type="security"`) || !strings.Contains(doc, `<package name="remote"`) {
		t.Errorf("advisory not copied whole:\n%s", doc)
	}

	for name, body := range map[string]string{
		"not xml":    "hello",
		"wrong root": "<metadata/>",
		"no id":      "<updates><update><title>x</title></update></updates>",
	} {
		if rec := f.do(t, http.MethodPut, "/repository/rpm-hosted/updateinfo.xml", strings.NewReader(body)); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: PUT = %d, want 400", name, rec.Code)
		}
	}
}
