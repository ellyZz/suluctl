package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

func uploadTo(t *testing.T, m *mockSulu, dir string, extra ...string) (code int, out, errOut string) {
	t.Helper()
	var o, e bytes.Buffer
	args := append([]string{"--results", dir, "--url", m.srv.URL, "--token", "secret-token", "--project", "1"}, extra...)
	code = uploadNoBackoff(t, args, &o, &e)
	if strings.Contains(o.String()+e.String(), "secret-token") {
		t.Error("the token was printed")
	}
	return code, o.String(), e.String()
}

func resultsDir(t *testing.T, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, n := range names {
		p := filepath.Join(dir, filepath.FromSlash(n))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFixture(t, filepath.Dir(p), filepath.Base(p), n)
	}
	return dir
}

func gitlabEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"CI_COMMIT_TITLE", "CI_DEFAULT_BRANCH", "CI_PIPELINE_NAME", "CI_PIPELINE_URL",
		"CI_JOB_RETRY_COUNT", "GITLAB_USER_LOGIN"} {
		t.Setenv(k, "")
	}
	for k, v := range map[string]string{"GITLAB_CI": "true", "CI_PROJECT_PATH": "acme/shop", "CI_PIPELINE_ID": "77",
		"CI_COMMIT_BRANCH": "main", "CI_COMMIT_SHA": "abc", "CI_JOB_TOKEN": "job-secret"} {
		t.Setenv(k, v)
	}
}

func TestUploadSendsContextAndSession(t *testing.T) {
	neutralizeEnv(t)
	gitlabEnv(t)
	t.Setenv("SULU_BRANCH", "from-env")
	t.Setenv("SULU_PR_NUMBER", "false")
	m := newMockSulu(t)
	m.sessionID = "s-1"
	code, _, errOut := uploadTo(t, m, resultsDir(t, "a-result.json"),
		"--suite", "api", "--variant", "chrome", "--commit", "def")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	want := map[string]any{"projectId": 1.0, "runKey": "gitlab:acme/shop:77:api", "suite": "api", "variant": "chrome",
		"source": map[string]any{"provider": "gitlab", "repository": "acme/shop", "branch": "from-env", "commitSha": "def"}}
	if !reflect.DeepEqual(m.createReq, want) {
		t.Errorf("request:\nwant %v\ngot  %v", want, m.createReq)
	}
	if !reflect.DeepEqual(m.fileSessions, []string{"s-1"}) || m.finishReq["sessionId"] != "s-1" {
		t.Errorf("session id not used: files %v, finish %v", m.fileSessions, m.finishReq)
	}
	if !strings.Contains(errOut, "SULU_PR_NUMBER") {
		t.Errorf("a bad number must be reported:\n%s", errOut)
	}
}

func TestUploadToOlderServer(t *testing.T) {
	neutralizeEnv(t)
	gitlabEnv(t)
	m := newMockSulu(t)
	if code, _, errOut := uploadTo(t, m, resultsDir(t, "a-result.json")); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !reflect.DeepEqual(m.fileSessions, []string{""}) || len(m.finishReq) != 0 {
		t.Errorf("no session id may be sent: files %v, finish %v", m.fileSessions, m.finishReq)
	}
}

func TestUploadOutsideCIHasNoRunKey(t *testing.T) {
	neutralizeEnv(t)
	m := newMockSulu(t)
	uploadTo(t, m, resultsDir(t, "a-result.json"))
	m.mu.Lock()
	defer m.mu.Unlock()
	if !reflect.DeepEqual(m.createReq, map[string]any{"projectId": 1.0}) {
		t.Errorf("got %v", m.createReq)
	}
}

func TestUploadExitCodes(t *testing.T) {
	for _, session := range []string{"", "s-1"} {
		for _, c := range []struct {
			name    string
			files   []string
			answers map[string][]string
			kinds   map[string]string
			code    int
			output  string
		}{
			{"all imported", []string{"a-result.json"}, nil, nil, 0, "parsed     1"},
			{"damaged file", []string{"a-result.json", "b-result.json"},
				map[string][]string{"b-result.json": {"FAILED MALFORMED_JSON: cut off"}}, nil,
				1, "b-result.json  MALFORMED_JSON: cut off"},
			{"nothing is a report", []string{"notes.docx"},
				map[string][]string{"notes.docx": {"IGNORED"}}, map[string]string{"notes.docx": "UNKNOWN"},
				1, "ignored files (not a test report):\n  notes.docx"},
			{"ignored file beside a report", []string{"a-result.json", "notes.docx"},
				map[string][]string{"notes.docx": {"IGNORED"}}, map[string]string{"notes.docx": "UNKNOWN"}, 0, "ignored    1"},
			{"uploaded before", []string{"a-result.json"},
				map[string][]string{"a-result.json": {"DUPLICATE"}}, nil, 0, "duplicate  1"},
			{"not stored, then stored", []string{"a-result.json", "b-result.json"},
				map[string][]string{"b-result.json": {"FAILED NOT_STORED: send it again"}}, nil, 0, "failed     0"},
			{"never stored", []string{"a-result.json", "b-result.json"},
				map[string][]string{"b-result.json": {"FAILED NOT_STORED: x", "FAILED NOT_STORED: x", "FAILED NOT_STORED: x", "FAILED NOT_STORED: x"}}, nil,
				1, "b-result.json  NOT_STORED: x"},
		} {
			t.Run(c.name+" "+session, func(t *testing.T) {
				neutralizeEnv(t)
				m := newMockSulu(t)
				m.sessionID, m.kinds = session, c.kinds
				m.answers = map[string][]string{}
				for k, v := range c.answers {
					m.answers[k] = v
				}
				code, out, errOut := uploadTo(t, m, resultsDir(t, c.files...))
				if code != c.code || !strings.Contains(out, c.output) {
					t.Errorf("want exit %d and %q, got %d:\n%s%s", c.code, c.output, code, out, errOut)
				}
			})
		}
	}
}

func TestUploadFinalFailureIsSentOnce(t *testing.T) {
	neutralizeEnv(t)
	m := newMockSulu(t)
	m.sessionID = "s-1"
	m.answers = map[string][]string{"a-result.json": {"FAILED MALFORMED_JSON: x"}}
	uploadTo(t, m, resultsDir(t, "a-result.json"))
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.uploads != 1 {
		t.Errorf("want 1 upload, got %d", m.uploads)
	}
}

// The ledger covers the whole launch: another job's damaged file is not ours.
func TestUploadIgnoresFailuresOfParallelJobs(t *testing.T) {
	neutralizeEnv(t)
	m := newMockSulu(t)
	m.sessionID = "s-1"
	m.ledger = []map[string]string{{"fileName": "other-result.json", "kind": "ALLURE_RESULT", "status": "FAILED", "error": "MALFORMED_JSON"}}
	code, out, _ := uploadTo(t, m, resultsDir(t, "a-result.json"))
	if code != 0 || strings.Contains(out, "other-result.json") {
		t.Errorf("exit %d:\n%s", code, out)
	}
}

func TestHelpDoesNotPrintTheToken(t *testing.T) {
	neutralizeEnv(t)
	t.Setenv("SULU_TOKEN", "secret-token")
	for name, run := range map[string]func([]string, *bytes.Buffer) int{
		"upload":   func(a []string, b *bytes.Buffer) int { return Upload(a, b, b, "test") },
		"watch":    func(a []string, b *bytes.Buffer) int { return Watch(a, b, b, "test") },
		"sync":     func(a []string, b *bytes.Buffer) int { return Sync(a, b, b, "test") },
		"sync-ids": func(a []string, b *bytes.Buffer) int { return SyncIDs(a, b, b, "test") },
	} {
		var b bytes.Buffer
		run([]string{"-h"}, &b)
		if b.Len() == 0 || strings.Contains(b.String(), "secret-token") {
			t.Errorf("%s -h:\n%s", name, b.String())
		}
	}
}

func fastWatch(t *testing.T, keepAlive time.Duration) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("sh not available")
	}
	neutralizeEnv(t)
	watchNoBackoff(t)
	oldTick, oldKeep := watchTick, keepAliveInterval
	watchTick, keepAliveInterval = 50*time.Millisecond, keepAlive
	t.Cleanup(func() { watchTick, keepAliveInterval = oldTick, oldKeep })
}

func watchOn(m *mockSulu, dir, script string) (int, string, string) {
	var o, e bytes.Buffer
	code := Watch([]string{"--results", dir, "--url", m.srv.URL, "--token", "t", "--project", "1", "--", "sh", "-c", script}, &o, &e, "test")
	return code, o.String(), e.String()
}

func TestWatchKeepsSilentSessionAlive(t *testing.T) {
	for _, session := range []string{"s-1", ""} {
		fastWatch(t, 100*time.Millisecond)
		m := newMockSulu(t)
		m.sessionID = session
		if code, _, errOut := watchOn(m, t.TempDir(), "sleep 0.6"); code != 0 {
			t.Fatalf("exit %d: %s", code, errOut)
		}
		m.mu.Lock()
		if (m.keepAlives > 0) != (session != "") {
			t.Errorf("session %q: %d keep-alives", session, m.keepAlives)
		}
		m.mu.Unlock()
	}
}

func TestWatchKeepsExitCodeAndPrintsProblems(t *testing.T) {
	for _, want := range []int{0, 7} {
		fastWatch(t, time.Hour)
		m := newMockSulu(t)
		m.sessionID = "s-1"
		m.answers = map[string][]string{"a-result.json": {"FAILED MALFORMED_JSON: cut off"}}
		code, out, errOut := watchOn(m, resultsDir(t, "a-result.json"), "exit "+string(rune('0'+want)))
		if code != want {
			t.Errorf("want the command's exit code %d, got %d", want, code)
		}
		if !strings.Contains(out, "a-result.json  MALFORMED_JSON: cut off") || !strings.Contains(errOut, "no test report") {
			t.Errorf("problems must be printed:\n%s%s", out, errOut)
		}
	}
}

// A file the server could not store during the run gets another chance at the end.
func TestWatchSendsUnstoredFileAgainAtTheEnd(t *testing.T) {
	fastWatch(t, time.Hour)
	m := newMockSulu(t)
	m.sessionID = "s-1"
	bad := "FAILED NOT_STORED: x"
	m.answers = map[string][]string{"a-result.json": {bad, bad, bad, bad}}
	_, out, errOut := watchOn(m, resultsDir(t, "a-result.json"), "sleep 0.5")
	if !strings.Contains(out, "parsed     1") || !strings.Contains(out, "failed     0") {
		t.Errorf("got:\n%s%s", out, errOut)
	}
}
