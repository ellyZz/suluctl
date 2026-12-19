package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ellyZz/suluctl/internal/verify"
)

func jsonBody(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// withoutIDs drops ids and timestamps so two servers' documents can be compared by content.
func withoutIDs(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, val := range x {
			if k != "id" {
				out[k] = withoutIDs(val)
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i := range x {
			out[i] = withoutIDs(x[i])
		}
		return out
	}
	return v
}

// The real server parsed this document into ten requirements with their
// bodies and scenarios. The same document must come out the same here.
func TestSpecificationMatchesRealServer(t *testing.T) {
	h := seeded(t)
	real := loadGolden(t, "specification").Body
	sync := jsonBody(map[string]any{"revision": "golden", "documents": []any{map[string]any{
		"path": field(real, "path"), "title": field(real, "title"), "content": field(real, "content")}}})

	g := loadGolden(t, "specifications_sync")
	code, got := call(t, h, "PUT", "/api/projects/1/specifications/sync", sync)
	if code != g.Status || !reflect.DeepEqual(got, g.Body) {
		t.Fatalf("sync: %d %v, real server %v", code, got, g.Body)
	}
	if _, again := call(t, h, "PUT", "/api/projects/1/specifications/sync", sync); field(again, "unchanged") != 1.0 || field(again, "created") != 0.0 {
		t.Errorf("the same documents again must change nothing: %v", again)
	}

	code, doc := call(t, h, "GET", "/api/specifications/1", "")
	if code != http.StatusOK {
		t.Fatalf("get: %d", code)
	}
	if diffs := sameShape("body", real, doc); len(diffs) > 0 {
		t.Errorf("structure:\n  %s", strings.Join(diffs, "\n  "))
	}
	if !reflect.DeepEqual(withoutIDs(field(doc, "requirements")), withoutIDs(field(real, "requirements"))) {
		t.Errorf("requirements, bodies or scenarios differ from the real server's parse")
	}
	if !reflect.DeepEqual(field(doc, "summary"), field(real, "summary")) {
		t.Errorf("summary %v, real server %v", field(doc, "summary"), field(real, "summary"))
	}

	list := loadGolden(t, "specifications")
	code, got = call(t, h, "GET", "/api/projects/1/specifications", "")
	if code != list.Status || len(sameShape("body", list.Body, got)) > 0 {
		t.Errorf("list: %d %v", code, sameShape("body", list.Body, got))
	}
}

const authSpec = "### Requirement: Login\nUsers SHALL log in.\n\n#### Scenario: Valid\n- **WHEN** x\n- **THEN** y\n\n### Requirement: Password reset\nUsers SHALL reset.\n\n### Requirement: Logout\nUsers SHALL log out.\n"

func syncAuth(t *testing.T, h http.Handler, links any) (int, any) {
	t.Helper()
	req := map[string]any{"documents": []any{map[string]any{"path": "openspec/specs/user-auth/spec.md", "title": "user-auth", "content": authSpec}}}
	if links != nil {
		req["links"] = links
	}
	return call(t, h, "PUT", "/api/projects/1/specifications/sync", jsonBody(req))
}

func link(requirement string, testIDs ...string) map[string]any {
	return map[string]any{"path": "openspec/specs/user-auth/spec.md", "requirement": requirement, "testIds": testIDs}
}

func requirementStates(t *testing.T, h http.Handler) map[string]string {
	t.Helper()
	_, doc := call(t, h, "GET", "/api/specifications/1", "")
	out := map[string]string{}
	for _, q := range field(doc, "requirements").([]any) {
		out[field(q, "name").(string)] = field(q, "coverage").(string) + "/" + field(q, "verification").(string)
	}
	return out
}

func TestMarkerLinksGiveRequirementsAStatus(t *testing.T) {
	h := seeded(t) // logsIn passed, rejectsBadPassword failed, resetsPassword skipped
	const p = "com.example.AuthTest."
	if code, got := syncAuth(t, h, []any{
		link("login", p+"logsIn"), // case and spacing differ from the heading
		link("Password reset", p+"rejectsBadPassword"),
		link("Logout", p+"resetsPassword"),
		link("", p+"logsIn"), // the spec as a whole
	}); code != http.StatusOK {
		t.Fatalf("sync: %d %v", code, got)
	}
	want := map[string]string{
		"Login":          "PARTIAL/PASSING", // it has a scenario with no link of its own: the real server's rule
		"Password reset": "COVERED/FAILING",
		"Logout":         "COVERED/UNVERIFIED", // a skipped test proves nothing
	}
	if got := requirementStates(t, h); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
	_, doc := call(t, h, "GET", "/api/specifications/1", "")
	if l := field(doc, "requirements", 1, "links", 0); field(l, "testCaseDisplayId") != "REPO-2" || field(l, "latestStatus") != "FAILED" {
		t.Errorf("link row: %v", l)
	}
	if s := field(doc, "summary"); field(s, "passing") != 1.0 || field(s, "failing") != 1.0 || field(s, "unverified") != 1.0 || field(s, "partial") != 1.0 {
		t.Errorf("summary: %v", s)
	}

	// logsIn is linked twice (to the spec and to Login) and must count once.
	_, overview := call(t, h, "GET", "/api/projects/1/overview", "")
	if spec := field(overview, "specs", 0); field(spec, "tests") != 3.0 || field(spec, "status") != "failing" || len(field(spec, "failedTests").([]any)) != 1 {
		t.Errorf("overview spec: %v", spec)
	}

	// Documents synced again without links (an older client): links stay.
	syncAuth(t, h, nil)
	if got := requirementStates(t, h); !reflect.DeepEqual(got, want) {
		t.Errorf("a sync without links must keep them: %v", got)
	}
	// The repository owns the links: a marker removed there removes the link here.
	syncAuth(t, h, []any{link("Login", p+"logsIn")})
	if got := requirementStates(t, h); got["Password reset"] != "UNCOVERED/UNVERIFIED" || got["Login"] != "PARTIAL/PASSING" {
		t.Errorf("after the marker was removed: %v", got)
	}

	for name, bad := range map[string]any{
		"unknown requirement":   []any{link("Sign up", p+"logsIn")},
		"unknown specification": []any{map[string]any{"path": "openspec/specs/nope/spec.md", "testIds": []string{"x"}}},
	} {
		if code, got := syncAuth(t, h, bad); code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %v", name, code, got)
		}
	}
	if got := requirementStates(t, h); got["Login"] != "PARTIAL/PASSING" {
		t.Errorf("a refused sync must change nothing: %v", got)
	}
}

// The repository can declare a link before the test has ever been reported.
func TestLinkBeforeTheFirstReport(t *testing.T) {
	h := newServer(t)
	call(t, h, "POST", "/api/projects", `{"name":"My repo","key":"REPO"}`)
	syncAuth(t, h, []any{link("Login", "com.example.AuthTest.logsIn")})
	if got := requirementStates(t, h); got["Login"] != "PARTIAL/UNVERIFIED" {
		t.Fatalf("before any report: %v", got)
	}
	upload(t, h, "/api/import/runs", map[string]string{"projectId": "1"}, map[string]string{"junit.xml": junitReport})
	if got := requirementStates(t, h); got["Login"] != "PARTIAL/PASSING" {
		t.Errorf("after the report: %v", got)
	}
}

// `suluctl verify` and the server must give every spec and requirement the
// same status for the same repository: both go through verify.StatusOf.
func TestOverviewAgreesWithVerify(t *testing.T) {
	repo := t.TempDir()
	write := func(rel, content string) string {
		p := filepath.Join(repo, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(content), 0o644)
		return p
	}
	write("openspec/specs/user-auth/spec.md", authSpec)
	write("openspec/specs/billing/spec.md", "### Requirement: Invoice\nx\n")
	write("src/test/java/com/example/AuthTest.java", "// @spec user-auth\n// @spec user-auth#Login\nclass AuthTest {}\n")
	report := write("build/junit.xml", junitReport)

	specs, _ := verify.ParseSpecs(filepath.Join(repo, "openspec/specs"))
	markers, _ := verify.ScanMarkers(repo)
	tests, _ := verify.ParseReports([]string{report})
	local := verify.Compute(specs, markers, tests)
	links, problems := verify.Links(specs, markers, tests)
	if len(problems) > 0 || len(links) != 2 {
		t.Fatalf("links %v, problems %v", links, problems)
	}

	h := newServer(t)
	call(t, h, "POST", "/api/projects", `{"name":"My repo","key":"REPO"}`)
	upload(t, h, "/api/import/runs", map[string]string{"projectId": "1"}, map[string]string{"junit.xml": junitReport})
	var docs, sent []any
	for _, s := range specs {
		content, _ := os.ReadFile(filepath.Join(repo, "openspec/specs", s.ID, "spec.md"))
		docs = append(docs, map[string]any{"path": "openspec/specs/" + s.ID + "/spec.md", "title": s.ID, "content": string(content)})
	}
	for _, l := range links {
		sent = append(sent, map[string]any{"path": "openspec/specs/" + l.Spec + "/spec.md", "requirement": l.Requirement, "testIds": l.TestIDs})
	}
	if code, got := call(t, h, "PUT", "/api/projects/1/specifications/sync", jsonBody(map[string]any{"documents": docs, "links": sent})); code != http.StatusOK {
		t.Fatalf("sync: %d %v", code, got)
	}

	_, overview := call(t, h, "GET", "/api/projects/1/overview", "")
	remote := map[string]string{}
	for _, s := range field(overview, "specs").([]any) {
		remote[field(s, "title").(string)] = field(s, "status").(string)
		for _, q := range field(s, "requirements").([]any) {
			remote[field(s, "title").(string)+"#"+field(q, "name").(string)] = field(q, "status").(string)
		}
	}
	want := map[string]string{}
	for _, s := range local.Specs {
		want[s.ID] = s.Status
		for _, q := range s.Requirements {
			want[s.ID+"#"+q.Name] = q.Status
		}
	}
	if !reflect.DeepEqual(remote, want) {
		t.Errorf("server %v\nverify %v", remote, want)
	}
	if want["user-auth"] != verify.Failing || want["user-auth#Login"] != verify.Failing || want["billing"] != verify.Unverified {
		t.Errorf("the fixture should exercise failing and unverified: %v", want)
	}
	for name, counts := range map[string]verify.Counts{"specCounts": local.SpecCounts, "requirementCounts": local.RequirementCount} {
		if got := field(overview, name); field(got, "failing") != float64(counts.Failing) || field(got, "unverified") != float64(counts.Unverified) || field(got, "passing") != float64(counts.Passing) {
			t.Errorf("%s: server %v, verify %+v", name, got, counts)
		}
	}
}

// The real server gained the same endpoint; this is its recorded answer for a
// project with a regression, a fix, a failing requirement and an unverified spec.
func TestOverviewMatchesRealServer(t *testing.T) {
	h := seeded(t)
	const p = "com.example.AuthTest."
	syncAuth(t, h, []any{link("Login", p+"rejectsBadPassword"), link("Logout", p+"logsIn")})
	g := loadGolden(t, "overview")
	code, got := call(t, h, "GET", "/api/projects/1/overview", "")
	if code != g.Status {
		t.Fatalf("status %d, real server %d", code, g.Status)
	}
	if diffs := sameShape("body", g.Body, got); len(diffs) > 0 {
		t.Errorf("structure:\n  %s", strings.Join(diffs, "\n  "))
	}
}

func TestOverviewShowsWhatChanged(t *testing.T) {
	h := newServer(t)
	call(t, h, "POST", "/api/projects", `{"name":"My repo","key":"REPO"}`)
	if _, empty := call(t, h, "GET", "/api/projects/1/overview", ""); field(empty, "latestLaunch") != nil || len(field(empty, "specs").([]any)) != 0 {
		t.Fatalf("a project with no data has nothing to show: %v", empty)
	}
	run := func(a, b string) {
		report := `<testsuite><testcase classname="T" name="a">` + a + `</testcase><testcase classname="T" name="b">` + b + `</testcase></testsuite>`
		upload(t, h, "/api/import/runs", map[string]string{"projectId": "1"}, map[string]string{"junit.xml": report})
	}
	run("", "<failure/>")
	if _, one := call(t, h, "GET", "/api/projects/1/overview", ""); field(one, "previousLaunch") != nil || field(one, "latestLaunch", "totalTests") != 2.0 {
		t.Errorf("one launch: totals, and no earlier launch to compare with: %v", one)
	}
	run("<failure/>", "")
	_, two := call(t, h, "GET", "/api/projects/1/overview", "")
	if got := field(two, "changes", "newlyFailing").([]any); len(got) != 1 || field(got[0], "name") != "a" {
		t.Errorf("newly failing: %v", got)
	}
	if got := field(two, "changes", "fixed").([]any); len(got) != 1 || field(got[0], "name") != "b" {
		t.Errorf("fixed: %v", got)
	}
}
