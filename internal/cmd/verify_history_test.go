package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ellyZz/suluctl/internal/verify"
)

// historyRepo is a repository whose single report can be replaced; every
// replacement is a new test run.
type historyRepo struct {
	t    *testing.T
	root string
	runs int
}

func newHistoryRepo(t *testing.T) *historyRepo {
	return &historyRepo{t: t, root: verifyRepo(t, map[string]string{
		"openspec/specs/user-auth/spec.md":  authSpec,
		"src/test/java/com/x/AuthTest.java": authTest,
	})}
}

func (r *historyRepo) report(content string) {
	r.t.Helper()
	verifyRepoWrite(r.t, r.root, "junit.xml", content)
	r.runs++
	at := time.Date(2026, 1, 1, 0, r.runs, 0, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(r.root, "junit.xml"), at, at); err != nil {
		r.t.Fatal(err)
	}
}

func (r *historyRepo) verify(args ...string) (stdout, stderr string) {
	r.t.Helper()
	var out, errW bytes.Buffer
	if code := Verify(append([]string{"--dir", r.root}, args...), &out, &errW); code != 0 {
		r.t.Fatalf("exit %d\n%s", code, errW.String())
	}
	return out.String(), errW.String()
}

func (r *historyRepo) history() verify.History {
	r.t.Helper()
	out, _ := r.verify("--json")
	var got struct{ History verify.History }
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		r.t.Fatalf("%v\n%s", err, out)
	}
	return got.History
}

func contains(t *testing.T, text string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Errorf("missing %q in:\n%s", w, text)
		}
	}
}

func TestHistoryFirstRunRegressionAndFix(t *testing.T) {
	r := newHistoryRepo(t)
	r.report(junitPass)
	out, _ := r.verify()
	contains(t, out, "No earlier run to compare with.")

	r.report(junitFail)
	out, _ = r.verify()
	contains(t, out, "now failing:\n    user-auth\n    user-auth#Login\n")
	// Asking again about the same reports must not lose the answer.
	h := r.history()
	if h.PreviousRun == nil || strings.Join(h.BecameFailing, ",") != "user-auth,user-auth#Login" {
		t.Fatalf("repeated command: %+v", h)
	}

	r.report(junitPass)
	out, _ = r.verify()
	contains(t, out, "now passing:\n    user-auth\n    user-auth#Login\n")

	r.report(junitPass)
	out, _ = r.verify()
	contains(t, out, "Nothing changed since the previous run")

	data, err := os.ReadFile(filepath.Join(r.root, verify.HistoryFile))
	if err != nil || strings.Count(string(data), "\n") != 4 {
		t.Fatalf("want 4 recorded runs (%v):\n%s", err, data)
	}
	if ignore, _ := os.ReadFile(filepath.Join(r.root, ".suluctl/.gitignore")); string(ignore) != "*\n" {
		t.Fatalf("the history directory must ignore itself, got %q", ignore)
	}
}

func TestHistoryReportsLostEvidence(t *testing.T) {
	r := newHistoryRepo(t)
	r.report(junitFail)
	r.verify()
	verifyRepoWrite(t, r.root, "src/test/java/com/x/AuthTest.java", "class AuthTest {}\n")
	if h := r.history(); strings.Join(h.NoLongerVerified, ",") != "user-auth,user-auth#Login" {
		t.Fatalf("removing a marker must not look like a fix: %+v", h)
	}
}

func TestHistoryDamagedFileIsKeptAside(t *testing.T) {
	for name, damage := range map[string]string{"cut short": `{"time":"2026-01-0`, "other JSON": "{}\n"} {
		t.Run(name, func(t *testing.T) {
			r := newHistoryRepo(t)
			r.report(junitPass)
			verifyRepoWrite(t, r.root, verify.HistoryFile, damage)
			out, errW := r.verify()
			contains(t, out, "Requirements: 1 passing", "No earlier run to compare with.")
			contains(t, errW, "is damaged", "line 1")
			if kept, _ := os.ReadFile(filepath.Join(r.root, ".suluctl/history.damaged.jsonl")); string(kept) != damage {
				t.Fatalf("damaged file not kept: %q", kept)
			}
			r.report(junitFail)
			if h := r.history(); h.Problem != "" || len(h.BecameFailing) != 2 {
				t.Fatalf("history did not recover: %+v", h)
			}
		})
	}
}

func TestHistoryThatCannotBeWritten(t *testing.T) {
	r := newHistoryRepo(t)
	r.report(junitPass)
	verifyRepoWrite(t, r.root, ".suluctl", "a file where the directory should be")
	out, errW := r.verify()
	contains(t, out, "Requirements: 1 passing")
	contains(t, errW, "history: cannot")
}

func TestHistoryKeepsTheLastRuns(t *testing.T) {
	r := newHistoryRepo(t)
	for i := range 53 {
		r.report([]string{junitPass, junitFail}[i%2])
		r.verify()
	}
	data, _ := os.ReadFile(filepath.Join(r.root, verify.HistoryFile))
	if n := strings.Count(string(data), "\n"); n != 50 {
		t.Fatalf("%d runs kept, want 50", n)
	}
}

func TestVerifyHTML(t *testing.T) {
	const evil = `<img src=https://evil.example/x onerror=alert(1)>`
	r := newHistoryRepo(t)
	verifyRepoWrite(t, r.root, "openspec/specs/user-auth/spec.md", authSpec+"### Requirement: "+evil+"\n")
	r.report(junitPass)
	r.verify()
	r.report(`<testsuite><testcase classname="com.x.AuthTest" name="&lt;script&gt;alert(1)&lt;/script&gt;"><failure/></testcase></testsuite>`)
	file := filepath.Join(t.TempDir(), "report.html")
	out, _ := r.verify("--html", file, "--json")
	if !json.Valid([]byte(out)) {
		t.Fatalf("--html must leave stdout a single JSON document:\n%s", out)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	page := string(data)
	contains(t, page, "1 requirement is failing", "Now failing", "user-auth#Login", "Password reset",
		"&lt;script&gt;alert(1)&lt;/script&gt;", "&lt;img src=https://evil.example/x", "default-src 'none'")
	// Nothing in the page may run or load: no script, no element or style that fetches.
	if m := regexp.MustCompile(`(?i)<(script|img|link|iframe|object|embed|video|audio|source|base)\b|url\(|@import`).FindString(page); m != "" {
		t.Fatalf("page contains %q", m)
	}
}

func TestVerifyHTMLNotWritable(t *testing.T) {
	r := newHistoryRepo(t)
	r.report(junitPass)
	var out, errW bytes.Buffer
	if code := Verify([]string{"--dir", r.root, "--html", filepath.Join(r.root, "no/such/dir/r.html")}, &out, &errW); code != 2 {
		t.Fatalf("exit %d, want 2: the requested report was not produced", code)
	}
}
