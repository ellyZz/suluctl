package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type hookAnswer struct{ Decision, Reason, SystemMessage string }

// stop runs the check the way an agent does. An empty answer lets it finish in silence.
func (r *historyRepo) stop(session string, continuing bool) hookAnswer {
	r.t.Helper()
	return r.stopIn(r.root, session, continuing, "default")
}

func (r *historyRepo) stopIn(cwd, session string, continuing bool, mode string) hookAnswer {
	r.t.Helper()
	event, _ := json.Marshal(map[string]any{"session_id": session, "cwd": cwd, "stop_hook_active": continuing, "permission_mode": mode})
	var out, errW bytes.Buffer
	if code := Hook([]string{"stop"}, bytes.NewReader(event), &out, &errW); code != 0 {
		r.t.Fatalf("exit %d: anything but 0 can hold the agent\n%s", code, errW.String())
	}
	var a hookAnswer
	if out.Len() > 0 {
		if err := json.Unmarshal(out.Bytes(), &a); err != nil {
			r.t.Fatalf("not one JSON document: %v\n%s", err, out.String())
		}
	}
	return a
}

func wantBlock(t *testing.T, a hookAnswer, want ...string) {
	t.Helper()
	if a.Decision != "block" {
		t.Fatalf("the agent must be sent back, got %+v", a)
	}
	contains(t, a.Reason, want...)
}

func wantSilence(t *testing.T, a hookAnswer) {
	t.Helper()
	if a != (hookAnswer{}) {
		t.Fatalf("want silence, got %+v", a)
	}
}

func TestHookFailingThenFixed(t *testing.T) {
	r := newHistoryRepo(t)
	r.report(junitFail)
	wantBlock(t, r.stop("s", false), `requirement "Login" of spec user-auth is failing: com.x.AuthTest.logsIn`)
	r.report(junitPass)
	wantSilence(t, r.stop("s", true))
	// The same failure in a later turn is news again.
	r.report(junitPass)
	wantSilence(t, r.stop("s", false))
	r.report(junitFail)
	wantBlock(t, r.stop("s2", false))
}

func TestHookDoesNotHoldTheAgentForever(t *testing.T) {
	r := newHistoryRepo(t)
	r.report(junitFail)
	wantBlock(t, r.stop("s", false))
	for _, continuing := range []bool{true, false} { // the same turn, then a later one
		a := r.stop("s", continuing)
		if a.Decision != "" || !strings.Contains(a.SystemMessage, `"Login"`) {
			t.Fatalf("continuing=%v: want to finish and the user told, got %+v", continuing, a)
		}
	}
	wantBlock(t, r.stop("another session", false))
}

func TestHookNewProblemWhileContinuing(t *testing.T) {
	r := newHistoryRepo(t)
	r.report(junitFail)
	wantBlock(t, r.stop("s", false))
	verifyRepoWrite(t, r.root, "src/test/java/com/x/AuthTest.java", "// @spec user-auth#Login\n// @spec user-atuh\n")
	wantBlock(t, r.stop("s", true), "AuthTest.java:2", "user-atuh")
	// Moving the mistake to another line does not make it a new one.
	verifyRepoWrite(t, r.root, "src/test/java/com/x/AuthTest.java", "// @spec user-auth#Login\n\n// @spec user-atuh\n")
	if a := r.stop("s", true); a.Decision != "" {
		t.Fatalf("got %+v", a)
	}
}

// Without a place to remember, the agent is sent back once per turn.
func TestHookWithoutMemory(t *testing.T) {
	r := newHistoryRepo(t)
	r.report(junitFail)
	verifyRepoWrite(t, r.root, ".suluctl", "a file where the directory should be")
	wantBlock(t, r.stop("s", false))
	if a := r.stop("s", true); a.Decision != "" || a.SystemMessage == "" {
		t.Fatalf("got %+v", a)
	}
}

func TestHookUnverified(t *testing.T) {
	r := newHistoryRepo(t)
	r.report(junitPass) // "Password reset" has no test
	wantSilence(t, r.stop("s", false))
	t.Setenv(verifyArgsEnv, "--strict")
	wantBlock(t, r.stop("s", false), `requirement "Password reset" of spec user-auth is unverified`)
	verifyRepoWrite(t, r.root, "src/test/java/com/x/LoginLimitTest.java", "// @spec user-auth#Login\n")
	wantBlock(t, r.stop("s2", false), `requirement "Login" of spec user-auth is unverified: no test in the reports from src/test/java/com/x/LoginLimitTest.java`)
}

func TestHookArgs(t *testing.T) {
	r := newHistoryRepo(t)
	verifyRepoWrite(t, r.root, "backend/out/junit.xml", junitFail)
	wantSilence(t, r.stop("s", false))
	t.Setenv(verifyArgsEnv, "--results backend/out")
	wantBlock(t, r.stop("s", false), "is failing")
	for _, bad := range []string{"--nope", "stray", "--results missing"} {
		t.Setenv(verifyArgsEnv, bad)
		if a := r.stop("s", false); a.Decision != "" || !strings.Contains(a.SystemMessage, "could not check") {
			t.Errorf("%s: a wrong setting must be shown and must not hold the agent: %+v", bad, a)
		}
	}
}

func TestHookStaysSilent(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"nothing at all": {"README.md": "x"},
		"no specs":       {"junit.xml": junitFail},
		"no markers":     {"openspec/specs/user-auth/spec.md": authSpec, "junit.xml": junitFail},
	} {
		r := &historyRepo{t: t, root: verifyRepo(t, files)}
		wantSilence(t, r.stop("s", false))
		if _, err := os.Stat(filepath.Join(r.root, ".suluctl")); err == nil {
			t.Errorf("%s: the check left files behind", name)
		}
	}
	r := newHistoryRepo(t)
	r.report(junitFail)
	wantSilence(t, r.stopIn(r.root, "s", false, "plan"))
	var out, errW bytes.Buffer
	if code := Hook([]string{"stop"}, strings.NewReader("not json"), &out, &errW); code != 0 || out.Len() > 0 {
		t.Fatalf("exit %d, %q", code, out.String())
	}
}

func TestHookFindsTheRepositoryFromASubdirectory(t *testing.T) {
	r := newHistoryRepo(t)
	r.report(junitFail)
	verifyRepoWrite(t, r.root, ".git", "gitdir: elsewhere") // a worktree has a file here
	wantBlock(t, r.stopIn(filepath.Join(r.root, "src/test"), "s", false, "default"))
}

// The check must name what `verify --gate` fails on, and nothing when it passes.
func TestHookAgreesWithTheGate(t *testing.T) {
	marker := "// @spec user-auth\nclass AuthTest {}\n"
	for name, c := range map[string]struct{ marker, report string }{
		"requirement passing": {authTest, junitPass}, "requirement failing": {authTest, junitFail},
		"spec passing": {marker, junitPass}, "spec failing": {marker, junitFail},
		"wrong marker": {"// @spec nope\n", junitPass},
	} {
		for _, flag := range []string{"--gate", "--strict"} {
			r := newHistoryRepo(t)
			verifyRepoWrite(t, r.root, "src/test/java/com/x/AuthTest.java", c.marker)
			r.report(c.report)
			t.Setenv(verifyArgsEnv, strings.TrimPrefix(flag, "--gate"))
			var out, errW bytes.Buffer
			gate := Verify([]string{"--dir", r.root, flag}, &out, &errW) == 1
			if got := r.stop("s", false).Decision == "block"; got != gate {
				t.Errorf("%s %s: gate fails %v, agent sent back %v", name, flag, gate, got)
			}
		}
	}
}

func TestHookKeepsMessagesAndMemoryShort(t *testing.T) {
	spec, marker, report := "", "", "<testsuite>"
	for i := range 30 {
		spec += fmt.Sprintf("### Requirement: R%d\n", i)
		marker += fmt.Sprintf("// @spec user-auth#R%d\n", i)
	}
	r := newHistoryRepo(t)
	verifyRepoWrite(t, r.root, "openspec/specs/user-auth/spec.md", spec)
	verifyRepoWrite(t, r.root, "src/test/java/com/x/AuthTest.java", marker)
	r.report(report + `<testcase classname="com.x.AuthTest" name="t"><failure/></testcase></testsuite>`)
	wantBlock(t, r.stop("s", false), "and 10 more")
	for i := range 25 {
		r.stop(fmt.Sprint("s", i), false)
	}
	if n := len(readSessions(filepath.Join(r.root, agentFile))); n != keptSessions {
		t.Fatalf("%d sessions kept, want %d", n, keptSessions)
	}
}
