package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/ellyZz/suluctl/internal/server"
)

const syncToken = "sync-test-token"

// localInstance runs the real Local server, so sync is tested against the
// contract it will actually meet.
func localInstance(t *testing.T) *httptest.Server {
	t.Helper()
	db, err := server.OpenDB(filepath.Join(t.TempDir(), "sulu.db"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(server.New(syncToken, fstest.MapFS{"index.html": {Data: []byte("x")}}, db, t.TempDir()))
	t.Cleanup(func() { srv.Close(); db.Close() })
	return srv
}

func runSync(t *testing.T, srv *httptest.Server, dir string, extra ...string) (int, string, string) {
	t.Helper()
	t.Setenv("SULU_URL", "")
	t.Setenv("SULU_TOKEN", "")
	t.Setenv("SULU_PROJECT_ID", "")
	var out, errW bytes.Buffer
	args := append([]string{"--dir", dir, "--url", srv.URL, "--token", syncToken}, extra...)
	return Sync(args, &out, &errW, "test"), out.String(), errW.String()
}

func getJSON(t *testing.T, srv *httptest.Server, path string) any {
	t.Helper()
	req, _ := http.NewRequest("GET", srv.URL+path, nil)
	req.Header.Set("Authorization", "Bearer "+syncToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("GET %s: %s", path, raw)
	}
	return v
}

func TestSyncSendsEverythingAndReportsTheInstancesVerdict(t *testing.T) {
	srv := localInstance(t)
	repo := verifyRepo(t, map[string]string{
		"openspec/specs/user-auth/spec.md":   authSpec,
		"src/test/java/com/x/AuthTest.java":  authTest, // @spec user-auth#Login
		"build/test-results/test/TEST-a.xml": junitFail,
	})

	code, out, errOut := runSync(t, srv, repo)
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}
	for _, want := range []string{"Specs:        0 passing, 1 failing, 0 unverified", "Requirements: 0 passing, 1 failing, 1 unverified", `requirement "Login"`} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout missing %q:\n%s", want, out)
		}
	}

	// No setup: the project is named after the repository directory.
	projects := getJSON(t, srv, "/api/projects").([]any)
	if len(projects) != 1 || projects[0].(map[string]any)["name"] != filepath.Base(repo) {
		t.Fatalf("projects: %v", projects)
	}
	spec := getJSON(t, srv, "/api/specifications/1").(map[string]any)
	login := spec["requirements"].([]any)[0].(map[string]any)
	if spec["path"] != "openspec/specs/user-auth/spec.md" || login["verification"] != "FAILING" || len(login["links"].([]any)) != 1 {
		t.Errorf("the instance must hold the spec and the marker's link: %v", login)
	}

	// Again, now passing: same project, same spec, a second launch, a new verdict.
	verifyRepoWrite(t, repo, "build/test-results/test/TEST-a.xml", junitPass)
	code, out, _ = runSync(t, srv, repo, "--gate")
	if code != 0 || !strings.Contains(out, "Specs:        1 passing, 0 failing, 0 unverified") {
		t.Fatalf("second sync: exit %d\n%s", code, out)
	}
	if n := len(getJSON(t, srv, "/api/projects").([]any)); n != 1 {
		t.Errorf("%d projects after a second sync", n)
	}
	if n := len(getJSON(t, srv, "/api/projects/1/specifications").([]any)); n != 1 {
		t.Errorf("%d specifications after a second sync", n)
	}
	if launches := getJSON(t, srv, "/api/launches/project/1").(map[string]any); launches["totalElements"] != 2.0 {
		t.Errorf("launches: %v", launches["totalElements"])
	}
}

// The instance only hears of tests that ran, so sync has to add the marked file that did not.
func TestSyncMarkedFileThatDidNotRun(t *testing.T) {
	srv := localInstance(t)
	repo := verifyRepo(t, map[string]string{
		"openspec/specs/user-auth/spec.md":        authSpec,
		"src/test/java/com/x/AuthTest.java":       authTest,
		"src/test/java/com/x/LoginLimitTest.java": authTest,
		"build/test-results/test/TEST-a.xml":      junitPass,
	})
	code, out, _ := runSync(t, srv, repo, "--strict")
	if code != 1 {
		t.Errorf("strict gate: exit %d", code)
	}
	for _, want := range []string{"Specs:        0 passing, 0 failing, 1 unverified", "Requirements: 0 passing, 0 failing, 2 unverified",
		"user-auth: marked files with no test in the reports:\n    src/test/java/com/x/LoginLimitTest.java"} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout missing %q:\n%s", want, out)
		}
	}
}

func TestSyncGateAndJSON(t *testing.T) {
	srv := localInstance(t)
	repo := verifyRepo(t, map[string]string{
		"openspec/specs/user-auth/spec.md":   authSpec,
		"src/test/java/com/x/AuthTest.java":  authTest,
		"build/test-results/test/TEST-a.xml": junitFail,
	})
	if code, _, _ := runSync(t, srv, repo, "--gate"); code != 1 {
		t.Errorf("gate on a failing requirement: exit %d", code)
	}
	code, out, _ := runSync(t, srv, repo, "--json")
	var got struct {
		SpecCounts struct{ Failing int }
		Specs      []struct{ ID, Status string }
	}
	if err := json.Unmarshal([]byte(out), &got); code != 0 || err != nil || got.SpecCounts.Failing != 1 || got.Specs[0].ID != "user-auth" {
		t.Fatalf("exit %d, stdout must be one JSON document: %v\n%s", code, err, out)
	}
}

func TestSyncPartialRepositories(t *testing.T) {
	srv := localInstance(t)
	resultsOnly := verifyRepo(t, map[string]string{"junit.xml": junitPass})
	if code, out, _ := runSync(t, srv, resultsOnly); code != 0 || !strings.Contains(out, "Tests:        1 passed") {
		t.Errorf("results only: exit %d\n%s", code, out)
	}
	specsOnly := verifyRepo(t, map[string]string{"openspec/specs/user-auth/spec.md": authSpec})
	code, out, _ := runSync(t, srv, specsOnly)
	if code != 0 || !strings.Contains(out, "Specs:        0 passing, 0 failing, 1 unverified") {
		t.Errorf("specs only: exit %d\n%s", code, out)
	}
	for _, p := range getJSON(t, srv, "/api/projects").([]any) {
		if p.(map[string]any)["name"] == filepath.Base(specsOnly) {
			id := int(p.(map[string]any)["id"].(float64))
			if launches := getJSON(t, srv, fmt.Sprintf("/api/launches/project/%d", id)).(map[string]any); launches["totalElements"] != 0.0 {
				t.Errorf("specs only must not create a launch: %v", launches["totalElements"])
			}
		}
	}
	if code, _, errOut := runSync(t, srv, verifyRepo(t, map[string]string{"README.md": "x"})); code != 2 || !strings.Contains(errOut, "nothing to verify") {
		t.Errorf("nothing found: exit %d %s", code, errOut)
	}
}

func TestSyncUnreachableOrRefused(t *testing.T) {
	repo := verifyRepo(t, map[string]string{"junit.xml": junitPass})

	srv := localInstance(t)
	dead := srv.URL
	srv.Close()
	t.Setenv("SULU_URL", "")
	t.Setenv("SULU_TOKEN", "")
	t.Setenv("SULU_PROJECT_ID", "")
	var out, errW bytes.Buffer
	if code := Sync([]string{"--dir", repo, "--url", dead, "--token", "x"}, &out, &errW, "test"); code != 3 || !strings.Contains(errW.String(), "suluctl up") {
		t.Errorf("nothing listening: exit %d, must name the start command: %s", code, errW.String())
	}

	live := localInstance(t)
	errW.Reset()
	if code := Sync([]string{"--dir", repo, "--url", live.URL, "--token", "wrong"}, &out, &errW, "test"); code != 3 || !strings.Contains(errW.String(), "credential") {
		t.Errorf("wrong token: exit %d %s", code, errW.String())
	}
	errW.Reset()
	if code := Sync([]string{"--dir", repo, "--url", live.URL, "--data", t.TempDir()}, &out, &errW, "test"); code != 3 || !strings.Contains(errW.String(), "suluctl up") {
		t.Errorf("no token anywhere: exit %d %s", code, errW.String())
	}
}

// The local instance's token is found without being passed.
func TestSyncReadsTheLocalToken(t *testing.T) {
	srv := localInstance(t)
	data := t.TempDir()
	verifyRepoWrite(t, data, "token", syncToken+"\n")
	t.Setenv("SULU_URL", "")
	t.Setenv("SULU_TOKEN", "")
	t.Setenv("SULU_PROJECT_ID", "")
	var out, errW bytes.Buffer
	repo := verifyRepo(t, map[string]string{"junit.xml": junitPass})
	if code := Sync([]string{"--dir", repo, "--url", srv.URL, "--data", data}, &out, &errW, "test"); code != 0 {
		t.Fatalf("exit %d %s", code, errW.String())
	}
}
