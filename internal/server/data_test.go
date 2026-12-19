package server

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The same three-test report the real server was recorded with.
const junitReport = `<?xml version="1.0" encoding="UTF-8"?>
<testsuite name="com.example.AuthTest" tests="3" failures="1" skipped="1" time="1.2">
  <testcase classname="com.example.AuthTest" name="logsIn" time="0.4"/>
  <testcase classname="com.example.AuthTest" name="rejectsBadPassword" time="0.5"><failure message="expected 401">stack</failure></testcase>
  <testcase classname="com.example.AuthTest" name="resetsPassword" time="0.0"><skipped/></testcase>
</testsuite>`

func call(t *testing.T, h http.Handler, method, target, body string) (int, any) {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var got any
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("%s %s: not JSON: %s", method, target, rec.Body)
		}
	}
	return rec.Code, got
}

func upload(t *testing.T, h http.Handler, target string, fields map[string]string, files map[string]string) (int, any) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		mw.WriteField(k, v)
	}
	// In name order, as a directory upload sends them: case numbers follow arrival order.
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		part, _ := mw.CreateFormFile("files", name)
		part.Write([]byte(files[name]))
	}
	mw.Close()
	req := httptest.NewRequest("POST", target, &buf)
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var got any
	json.Unmarshal(rec.Body.Bytes(), &got)
	return rec.Code, got
}

func field(v any, path ...any) any {
	for _, p := range path {
		switch key := p.(type) {
		case string:
			v = v.(map[string]any)[key]
		case int:
			v = v.([]any)[key]
		}
	}
	return v
}

// seeded reproduces what the real server was recorded with: one project, the
// same report imported twice.
func seeded(t *testing.T) http.Handler {
	t.Helper()
	h := newServer(t)
	if code, _ := call(t, h, "POST", "/api/projects", `{"name":"My repo","key":"REPO","workspaceId":"`+workspaceID+`"}`); code != http.StatusCreated {
		t.Fatalf("create project: %d", code)
	}
	for _, name := range []string{"import-1", "import-2"} {
		if code, body := upload(t, h, "/api/import/runs", map[string]string{"projectId": "1", "name": name}, map[string]string{"junit.xml": junitReport}); code != http.StatusOK {
			t.Fatalf("import: %d %v", code, body)
		}
	}
	return h
}

// Each section answers with the status and structure the real server
// recorded after the same project and the same two imports.
func TestSectionsMatchRealServer(t *testing.T) {
	h := seeded(t)
	for _, c := range []struct{ golden, method, target, body string }{
		{"projects", "GET", "/api/projects", ""},
		{"projects_card_stats", "GET", "/api/projects/card-stats", ""},
		{"launches", "GET", "/api/launches/project/1?page=0&size=20", ""},
		{"launch", "GET", "/api/launches/2", ""},
		{"launch_items", "GET", "/api/launches/2/items", ""},
		{"launch_tree", "POST", "/api/launches/2/tree", "{}"},
		{"result_history", "GET", "/api/test-results/5/history?limit=20", ""},
		{"result_fixtures", "GET", "/api/test-results/5/fixtures", ""},
		{"result_logs", "GET", "/api/test-results/5/logs?limit=100", ""},
		{"result_attachments_tree", "GET", "/api/test-results/5/attachments/tree", ""},
		{"test_cases_search", "POST", "/api/test-cases/search", `{"projectId":1}`},
		{"folder_tree", "POST", "/api/test-cases/folder-tree", `{"projectId":1}`},
		{"test_case", "GET", "/api/test-cases/1", ""},
		{"analytics", "GET", "/api/projects/1/analytics?period=30d", ""},
		{"analytics_kpi", "GET", "/api/projects/1/analytics/kpi?period=30d", ""},
		{"analytics_failing", "GET", "/api/projects/1/analytics/failing-tests?limit=5&period=30d", ""},
	} {
		t.Run(c.golden, func(t *testing.T) {
			g := loadGolden(t, c.golden)
			code, got := call(t, h, c.method, c.target, c.body)
			if code != g.Status {
				t.Fatalf("status %d, real server %d: %v", code, g.Status, got)
			}
			if diffs := sameShape("body", g.Body, got); len(diffs) > 0 {
				t.Errorf("%s %s\n  %s", c.method, c.target, strings.Join(diffs, "\n  "))
			}
			if want, ok := g.Body.([]any); ok {
				if have, _ := got.([]any); (len(want) == 0) != (len(have) == 0) {
					t.Errorf("real server returns %d item(s) here, got %d", len(want), len(have))
				}
			}
		})
	}
}

func TestCreateProject(t *testing.T) {
	h := newServer(t)
	g := loadGolden(t, "project_create")
	code, got := call(t, h, "POST", "/api/projects", `{"name":"My repo","key":"repo"}`)
	if code != g.Status || len(sameShape("body", g.Body, got)) > 0 {
		t.Fatalf("%d %v %v", code, got, sameShape("body", g.Body, got))
	}
	if field(got, "key") != "REPO" || len(field(got, "currentUserPermissions").([]any)) != 0 || field(got, "currentUserCanEdit") != false {
		t.Errorf("key, or permissions for actions the Local edition cannot perform: %v", got)
	}
	if code, got := call(t, h, "POST", "/api/projects", `{"name":"x"}`); code != http.StatusBadRequest || field(got, "errors", 0, "field") != "key" {
		t.Errorf("a missing key must be a validation error like the real server's: %d %v", code, got)
	}
	if code, _ := call(t, h, "POST", "/api/projects", `{"name":"Other","key":"REPO"}`); code != http.StatusConflict {
		t.Errorf("duplicate key: %d", code)
	}
}

// The numbers the interface shows must be right, not just shaped right.
func TestImportedLaunch(t *testing.T) {
	h := seeded(t)
	_, launch := call(t, h, "GET", "/api/launches/2", "")
	for key, want := range map[string]any{
		"number": 2.0, "name": "import-2", "executionState": "FINISHED", "outcome": "FAILED",
		"totalTests": 3.0, "passedTests": 1.0, "failedTests": 1.0, "skippedTests": 1.0, "brokenTests": 0.0,
	} {
		if field(launch, key) != want {
			t.Errorf("launch.%s = %v, want %v", key, field(launch, key), want)
		}
	}
	_, list := call(t, h, "GET", "/api/launches/project/1?page=0&size=1", "")
	if field(list, "totalElements") != 2.0 || field(list, "totalPages") != 2.0 || field(list, "content", 0, "name") != "import-2" || field(list, "last") != false {
		t.Errorf("paging, newest first: %v", list)
	}

	_, items := call(t, h, "GET", "/api/launches/2/items", "")
	failed := field(items, 1)
	if field(failed, "status") != "FAILED" || field(failed, "errorMessage") != "expected 401" || field(failed, "stackTrace") != "stack" ||
		field(failed, "durationMs") != 500.0 || field(failed, "testId") != "com.example.AuthTest.rejectsBadPassword" {
		t.Errorf("failed result: %v", failed)
	}

	// The second import must reuse the three cases, not create three more.
	_, cases := call(t, h, "POST", "/api/test-cases/search", `{"projectId":1}`)
	if got := field(cases, "items").([]any); len(got) != 3 || field(got[1], "displayId") != "REPO-2" {
		t.Errorf("cases: %v", cases)
	}
	_, history := call(t, h, "GET", "/api/test-results/5/history", "")
	if got := history.([]any); len(got) != 1 || field(got[0], "launchName") != "import-1" || field(got[0], "status") != "FAILED" {
		t.Errorf("history of the failed test: the earlier launch only: %v", history)
	}
}

// The same figures the real server computed for the same data.
func TestDashboardFigures(t *testing.T) {
	h := seeded(t)
	_, a := call(t, h, "GET", "/api/projects/1/analytics", "")
	if field(a, "passRateTrend", 1, "passRatePercent") != 33.3 || field(a, "statusDistribution", "failed") != 2.0 ||
		field(a, "statusDistribution", "passed") != 2.0 || field(a, "automationBreakdown", "automated") != 3.0 {
		t.Errorf("analytics: %v", a)
	}
	_, k := call(t, h, "GET", "/api/projects/1/analytics/kpi", "")
	if field(k, "passRate") != 33.0 || field(k, "testCases") != 3.0 {
		t.Errorf("kpi: %v", k)
	}
	_, f := call(t, h, "GET", "/api/projects/1/analytics/failing-tests?limit=5", "")
	if got := f.([]any); len(got) != 1 || field(got[0], "displayId") != "REPO-2" || field(got[0], "failedRuns") != 2.0 || field(got[0], "totalRuns") != 2.0 {
		t.Errorf("failing tests: %v", f)
	}
}

func TestImportSessionAsTheCLIUsesIt(t *testing.T) {
	h := newServer(t)
	call(t, h, "POST", "/api/projects", `{"name":"My repo","key":"REPO"}`)

	code, session := call(t, h, "POST", "/api/import/launches", `{"projectId":1,"name":"ci","clientUuid":"abc"}`)
	if code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, session)
	}
	if code, again := call(t, h, "POST", "/api/import/launches", `{"projectId":1,"clientUuid":"abc"}`); code != http.StatusOK || field(again, "launchId") != field(session, "launchId") {
		t.Errorf("a repeated clientUuid must return the same launch: %d %v", code, again)
	}
	if _, l := call(t, h, "GET", "/api/launches/1", ""); field(l, "executionState") != "IN_PROGRESS" || field(l, "outcome") != nil {
		t.Errorf("before finish: %v", l)
	}

	retry1 := `{"name":"t","fullName":"tests.test_a#t","status":"failed","start":1,"stop":10,"historyId":"h"}`
	retry2 := `{"name":"t","fullName":"tests.test_a#t","status":"passed","start":11,"stop":20,"historyId":"h"}`
	code, files := upload(t, h, "/api/import/launches/abc/files", nil, map[string]string{
		"1-result.json": retry1, "2-result.json": retry2, "notes.txt": "x", "junit.xml": junitReport})
	if code != http.StatusOK || len(field(files, "files").([]any)) != 4 {
		t.Fatalf("upload: %d %v", code, files)
	}
	// Uploading the older attempt again must not overwrite the newer one.
	upload(t, h, "/api/import/launches/abc/files", nil, map[string]string{"1-result.json": retry1})

	if code, _ := call(t, h, "POST", "/api/import/launches/abc/finish", `{}`); code != http.StatusOK {
		t.Fatalf("finish: %d", code)
	}
	_, l := call(t, h, "GET", "/api/launches/1", "")
	if field(l, "totalTests") != 4.0 || field(l, "passedTests") != 2.0 || field(l, "executionState") != "FINISHED" {
		t.Errorf("a retried test counts once, with its latest attempt: %v", l)
	}
	_, ledger := call(t, h, "GET", "/api/import/launches/abc/files", "")
	kinds := map[string]int{}
	for _, f := range ledger.([]any) { // a bare list: the CLI decodes it as one
		kinds[field(f, "kind").(string)+"/"+field(f, "status").(string)]++
	}
	if kinds["ALLURE_RESULT/PARSED"] != 3 || kinds["JUNIT_XML/PARSED"] != 1 || kinds["UNKNOWN/IGNORED"] != 1 {
		t.Errorf("ledger: %v", kinds)
	}

	if code, _ := call(t, h, "POST", "/api/import/launches", `{"projectId":99}`); code != http.StatusNotFound {
		t.Errorf("unknown project: %d", code)
	}
	if code, _ := call(t, h, "POST", "/api/import/launches/nope/finish", `{}`); code != http.StatusNotFound {
		t.Errorf("unknown launch: %d", code)
	}
}

func TestDataSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sulu.db")
	for i, want := range []float64{1, 1} {
		db, err := OpenDB(path)
		if err != nil {
			t.Fatal(err)
		}
		h := New(testToken, testWeb, db, t.TempDir())
		if i == 0 {
			call(t, h, "POST", "/api/projects", `{"name":"My repo","key":"REPO"}`)
		}
		_, projects := call(t, h, "GET", "/api/projects", "")
		if got := float64(len(projects.([]any))); got != want {
			t.Errorf("open %d: %v projects", i+1, got)
		}
		db.Close()
	}
}
