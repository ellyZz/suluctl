package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

// allureFiles is two real results (a failed Playwright test with steps and a
// passed JUnit 5 test with fixtures), their attachments and containers — the
// same files the real server was recorded with.
func allureFiles(t *testing.T) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join("testdata", "allure"))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join("testdata", "allure", e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files[e.Name()] = string(data)
	}
	return files
}

type allureProject struct {
	h                    http.Handler
	items                []any
	playwright, junit    float64 // ids of the two tests
	errorContext, upload any
}

func importedAllure(t *testing.T) allureProject {
	t.Helper()
	h := newServer(t)
	call(t, h, "POST", "/api/projects", `{"name":"Pets","key":"PET"}`)
	code, up := upload(t, h, "/api/import/runs", map[string]string{"projectId": "1", "name": "allure"}, allureFiles(t))
	if code != http.StatusOK {
		t.Fatalf("import: %d %v", code, up)
	}
	_, items := call(t, h, "GET", "/api/launches/1/items", "")
	p := allureProject{h: h, items: items.([]any), upload: up}
	for _, it := range p.items {
		switch {
		case field(it, "itemType") == "TEST" && field(it, "status") == "FAILED":
			p.playwright = field(it, "id").(float64)
		case field(it, "itemType") == "TEST":
			p.junit = field(it, "id").(float64)
		case field(it, "testName") == "error-context":
			p.errorContext = field(it, "id")
		}
	}
	return p
}

func target(format string, id any) string {
	return strings.Replace(format, "{id}", strings.TrimSuffix(strings.TrimSuffix(jsonBody(id), ".0"), ""), 1)
}

func names(list any, key string) []string {
	var out []string
	for _, x := range list.([]any) {
		out = append(out, field(x, key).(string))
	}
	sort.Strings(out)
	return out
}

func TestAllureImportMatchesRealServer(t *testing.T) {
	p := importedAllure(t)

	g := loadGolden(t, "allure_import")
	kinds := func(v any) []string {
		var out []string
		for _, f := range field(v, "files").([]any) {
			out = append(out, field(f, "fileName").(string)+" "+field(f, "kind").(string)+" "+field(f, "status").(string))
		}
		sort.Strings(out)
		return out
	}
	if !reflect.DeepEqual(kinds(p.upload), kinds(g.Body)) {
		t.Errorf("file kinds:\n got %v\nreal %v", kinds(p.upload), kinds(g.Body))
	}

	real := loadGolden(t, "allure_items").Body.([]any)
	if diffs := sameShape("items", any(real), any(p.items)); len(diffs) > 0 {
		t.Errorf("item structure:\n  %s", strings.Join(diffs, "\n  "))
	}
	// Same items, of the same kinds, with the same statuses and durations.
	describe := func(items []any) []string {
		var out []string
		for _, it := range items {
			out = append(out, strings.Join([]string{field(it, "itemType").(string), field(it, "testName").(string),
				field(it, "status").(string), jsonBody(field(it, "durationMs")), jsonBody(field(it, "hasStats")),
				jsonBody(field(it, "testId"))}, " | "))
		}
		sort.Strings(out)
		return out
	}
	if got, want := describe(p.items), describe(real); !reflect.DeepEqual(got, want) {
		t.Errorf("items:\n got %s\nreal %s", strings.Join(got, "\n     "), strings.Join(want, "\n     "))
	}
	// Each step hangs under the same parent as on the real server.
	parents := func(items []any) []string {
		byID := map[any]string{}
		for _, it := range items {
			byID[field(it, "id")] = field(it, "testName").(string)
		}
		var out []string
		for _, it := range items {
			out = append(out, field(it, "testName").(string)+" <- "+byID[field(it, "parentItemId")])
		}
		sort.Strings(out)
		return out
	}
	if got, want := parents(p.items), parents(real); !reflect.DeepEqual(got, want) {
		t.Errorf("step tree:\n got %v\nreal %v", got, want)
	}
	// In the order they started; an item with no start time comes last.
	if last := p.items[len(p.items)-1]; field(last, "startTime") != nil || field(last, "testName") != "sulu: PETSTORE-017" {
		t.Errorf("the item with no start time must be last: %v", field(last, "testName"))
	}

	launch := loadGolden(t, "allure_launch").Body
	_, got := call(t, p.h, "GET", "/api/launches/1", "")
	for _, key := range []string{"totalTests", "passedTests", "failedTests", "brokenTests", "skippedTests", "outcome"} {
		if field(got, key) != field(launch, key) {
			t.Errorf("launch.%s = %v, real server %v: steps and fixtures must not count", key, field(got, key), field(launch, key))
		}
	}
	tree := loadGolden(t, "allure_launch_tree").Body
	_, gotTree := call(t, p.h, "POST", "/api/launches/1/tree", "{}")
	ids := func(v any) []string {
		var out []string
		for _, r := range field(v, "root", "testResults").([]any) {
			out = append(out, field(r, "testId").(string)+" "+field(r, "displayId").(string)+" "+field(r, "testName").(string))
		}
		sort.Strings(out)
		return out
	}
	if !reflect.DeepEqual(ids(gotTree), ids(tree)) {
		t.Errorf("tree (the adapter's sulu_id label names the case):\n got %v\nreal %v", ids(gotTree), ids(tree))
	}
}

func TestLogAttachmentsBecomeLogLines(t *testing.T) {
	p := importedAllure(t)
	for name, id := range map[string]float64{"allure_logs_pw": p.playwright, "allure_logs_ju": p.junit} {
		g := loadGolden(t, name)
		_, got := call(t, p.h, "GET", target("/api/test-results/{id}/logs?limit=100", id), "")
		if diffs := sameShape("logs", g.Body, got); len(diffs) > 0 {
			t.Errorf("%s structure:\n  %s", name, strings.Join(diffs, "\n  "))
		}
		lines := func(v any) []string {
			var out []string
			for _, l := range v.([]any) {
				// The time of day is the report's; the date and zone are the server's.
				stamp := field(l, "timestamp").(string)
				out = append(out, field(l, "level").(string)+" "+field(l, "message").(string)+" "+field(l, "source").(string)+" "+stamp[strings.Index(stamp, "T")+3:])
			}
			return out
		}
		if !reflect.DeepEqual(lines(got), lines(g.Body)) {
			t.Errorf("%s:\n got %v\nreal %v", name, lines(got), lines(g.Body))
		}
	}
	if _, limited := call(t, p.h, "GET", target("/api/test-results/{id}/logs?limit=1", p.playwright), ""); len(limited.([]any)) != 1 {
		t.Errorf("limit=1 returned %d lines", len(limited.([]any)))
	}
}

func TestAttachmentsAndFixturesMatchRealServer(t *testing.T) {
	p := importedAllure(t)

	g := loadGolden(t, "allure_attachments_tree")
	_, tree := call(t, p.h, "GET", target("/api/test-results/{id}/attachments/tree", p.playwright), "")
	if diffs := sameShape("tree", g.Body, tree); len(diffs) > 0 {
		t.Fatalf("structure:\n  %s", strings.Join(diffs, "\n  "))
	}
	got, real := field(tree, 0), field(g.Body, 0)
	for _, key := range []string{"fileName", "fileType", "fileSize", "contentType"} {
		if field(got, key) != field(real, key) {
			t.Errorf("attachment.%s = %v, real server %v", key, field(got, key), field(real, key))
		}
	}
	// The file hangs on the step that produced it; the log attachment is not listed as a file.
	if field(got, "testResultId") != p.errorContext || len(tree.([]any)) != 1 {
		t.Errorf("tree: %v", tree)
	}
	if _, direct := call(t, p.h, "GET", target("/api/test-results/{id}/attachments", p.playwright), ""); len(direct.([]any)) != 0 {
		t.Errorf("the test itself has no file attachment, as on the real server: %v", direct)
	}

	fixtures := loadGolden(t, "allure_fixtures_ju")
	_, gotFixtures := call(t, p.h, "GET", target("/api/test-results/{id}/fixtures", p.junit), "")
	if diffs := sameShape("fixtures", fixtures.Body, gotFixtures); len(diffs) > 0 {
		t.Errorf("fixture structure:\n  %s", strings.Join(diffs, "\n  "))
	}
	if !reflect.DeepEqual(names(gotFixtures, "testName"), names(fixtures.Body, "testName")) || !reflect.DeepEqual(names(gotFixtures, "itemType"), names(fixtures.Body, "itemType")) {
		t.Errorf("fixtures: got %v, real %v", names(gotFixtures, "testName"), names(fixtures.Body, "testName"))
	}
	if _, none := call(t, p.h, "GET", target("/api/test-results/{id}/fixtures", p.playwright), ""); len(none.([]any)) != 0 {
		t.Errorf("the Playwright test has no fixtures on the real server: %v", none)
	}
}

func get(h http.Handler, target string, authed bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", target, nil)
	if authed {
		req.Header.Set("Authorization", "Bearer "+testToken)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestAttachmentDownload(t *testing.T) {
	p := importedAllure(t)
	_, tree := call(t, p.h, "GET", target("/api/test-results/{id}/attachments/tree", p.playwright), "")
	base := target("/api/test-results/{id}/attachments/", p.errorContext) + jsonBody(field(tree, 0, "id"))

	rec := get(p.h, base+"/download", true)
	want := allureFiles(t)["6092a8d3-a040-48f8-ac6e-1a154d1ed79f-attachment.md"]
	// The real server's headers for the same file: unknown type, forced download, no sniffing.
	if rec.Code != http.StatusOK || rec.Body.String() != want ||
		rec.Header().Get("Content-Type") != "application/octet-stream" ||
		rec.Header().Get("Content-Disposition") != `attachment; filename="6092a8d3-a040-48f8-ac6e-1a154d1ed79f-attachment.md"` ||
		rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("download: %d %v", rec.Code, rec.Header())
	}
	if rec := get(p.h, base+"/download", false); rec.Code != http.StatusUnauthorized {
		t.Errorf("download without the credential: %d", rec.Code)
	}
	// The attachment belongs to the step, not to the test: the address must name its owner.
	if rec := get(p.h, target("/api/test-results/{id}/attachments/", p.playwright)+jsonBody(field(tree, 0, "id"))+"/download", true); rec.Code != http.StatusNotFound {
		t.Errorf("download through another item: %d", rec.Code)
	}

	// <img> and <video> cannot send the credential: a short-lived token for one attachment.
	if rec := get(p.h, base+"/raw?token=nope", false); rec.Code != http.StatusUnauthorized {
		t.Errorf("raw with a made-up token: %d", rec.Code)
	}
	_, grant := call(t, p.h, "POST", base+"/access-token", "{}")
	token := field(grant, "token").(string)
	if rec := get(p.h, base+"/raw?token="+token, false); rec.Code != http.StatusOK || rec.Body.String() != want {
		t.Errorf("raw with its token: %d", rec.Code)
	}
	if rec := get(p.h, target("/api/test-results/{id}/attachments/", p.errorContext)+"999/raw?token="+token, false); rec.Code != http.StatusUnauthorized {
		t.Errorf("a token must open only its own attachment: %d", rec.Code)
	}
}

// An uploaded file may claim any type. One that could run in this origin must never be served as such.
func TestUploadedHTMLIsNeverServedAsHTML(t *testing.T) {
	h := newServer(t)
	call(t, h, "POST", "/api/projects", `{"name":"Pets","key":"PET"}`)
	result := func(source, mime string) string {
		return `{"uuid":"u-` + source + `","name":"t ` + source + `","fullName":"a.b#` + source + `","status":"passed","start":1000,"stop":2000,"historyId":"h-` + source + `",
			"attachments":[{"name":"page","source":"` + source + `","type":"` + mime + `"}]}`
	}
	upload(t, h, "/api/import/runs", map[string]string{"projectId": "1"}, map[string]string{
		"a-result.json": result("x-attachment.html", "text/html"), "x-attachment.html": "<script>alert(1)</script>",
		"b-result.json": result("y-attachment.svg", "image/svg+xml"), "y-attachment.svg": "<svg onload='alert(1)'/>",
		"c-result.json": result("z-attachment.png", "image/png"), "z-attachment.png": "png-bytes",
		"d-result.json": result("../../escape-attachment.txt", "text/x-other"), "escape-attachment.txt": "x",
	})
	_, items := call(t, h, "GET", "/api/launches/1/items", "")
	served := map[string]string{}
	for _, it := range items.([]any) {
		_, list := call(t, h, "GET", target("/api/test-results/{id}/attachments", field(it, "id")), "")
		for _, a := range list.([]any) {
			rec := get(h, target("/api/test-results/{id}/attachments/", field(it, "id"))+jsonBody(field(a, "id"))+"/download", true)
			served[field(a, "fileName").(string)] = rec.Header().Get("Content-Type") + " " + strings.SplitN(rec.Header().Get("Content-Disposition"), ";", 2)[0]
		}
	}
	want := map[string]string{
		"x-attachment.html":     "application/octet-stream attachment",
		"y-attachment.svg":      "image/svg+xml attachment", // an image for <img>, never a document
		"z-attachment.png":      "image/png inline",
		"escape-attachment.txt": "application/octet-stream attachment", // and its path was not followed
	}
	if !reflect.DeepEqual(served, want) {
		t.Errorf("got %v", served)
	}
}

// A later attempt of the same test replaces the earlier one's steps instead of adding to them.
func TestRetryReplacesSteps(t *testing.T) {
	h := newServer(t)
	call(t, h, "POST", "/api/projects", `{"name":"Pets","key":"PET"}`)
	attempt := func(stop, steps string) string {
		return `{"uuid":"u` + stop + `","name":"t","fullName":"a.b#t","status":"passed","start":1000,"stop":` + stop + `,"historyId":"h","steps":[` + steps + `]}`
	}
	step := func(name string) string { return `{"name":"` + name + `","status":"passed","start":1000,"stop":1001}` }
	code, session := call(t, h, "POST", "/api/import/launches", `{"projectId":1}`)
	if code != http.StatusCreated {
		t.Fatal(code)
	}
	files := "/api/import/launches/" + field(session, "launchUuid").(string) + "/files"
	upload(t, h, files, nil, map[string]string{"1-result.json": attempt("2000", step("first try")+","+step("first try again"))})
	upload(t, h, files, nil, map[string]string{"2-result.json": attempt("3000", step("second try"))})
	upload(t, h, files, nil, map[string]string{"1-result.json": attempt("2000", step("late arrival of the first"))})
	_, items := call(t, h, "GET", "/api/launches/1/items", "")
	if got := names(items, "testName"); !reflect.DeepEqual(got, []string{"second try", "t"}) {
		t.Errorf("items after a retry: %v", got)
	}
}

func TestParseLog(t *testing.T) {
	start := time.Date(2026, 8, 10, 7, 0, 0, 0, time.UTC)
	got := parseLog("12:49:13.745 INFO  first\r\n\n[WARN] no time of its own\n2026-06-19 23:59:00.5 error with a date\nplain line\n10:15:30\n", start)
	type line struct{ at, level, message string }
	var lines []line
	for _, e := range got {
		lines = append(lines, line{e.at.Format("2006-01-02T15:04:05.000"), e.level, e.message})
	}
	// These follow the real server's parser line for line, quirks included.
	want := []line{
		{"2026-08-10T12:49:13.745", "INFO", "first"},
		{"2026-08-10T12:49:13.745", "WARN", "no time of its own"}, // carries the previous line's time
		{"2026-06-19T23:59:00.500", "ERROR", "with a date"},       // a leading level word is taken as the level, in any case
		{"2026-06-19T23:59:00.500", "INFO", "plain line"},
		{"2026-08-10T10:15:30.000", "INFO", "10:15:30"}, // a bare time is kept as its own message
	}
	if !reflect.DeepEqual(lines, want) {
		t.Errorf("got %v", lines)
	}
}
