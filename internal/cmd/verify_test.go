package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func verifyRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, content := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func verifyRepoWrite(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

const (
	authSpec  = "### Requirement: Login\n### Requirement: Password reset\n"
	authTest  = "// @spec user-auth#Login\nclass AuthTest {}\n"
	junitPass = `<testsuite><testcase classname="com.x.AuthTest" name="logsIn"/></testsuite>`
	junitFail = `<testsuite><testcase classname="com.x.AuthTest" name="logsIn"><failure/></testcase></testsuite>`
)

func TestVerify(t *testing.T) {
	full := map[string]string{
		"openspec/specs/user-auth/spec.md":   authSpec,
		"src/test/java/com/x/AuthTest.java":  authTest,
		"build/test-results/test/TEST-a.xml": junitPass,
	}
	failing := map[string]string{
		"openspec/specs/user-auth/spec.md":   authSpec,
		"src/test/java/com/x/AuthTest.java":  authTest,
		"build/test-results/test/TEST-a.xml": junitFail,
	}
	cases := []struct {
		name  string
		files map[string]string
		args  []string
		code  int
		out   string
	}{
		{"specs, reports and markers", full, nil, 0, "Specs:        1 passing, 0 failing, 0 unverified"},
		{"requirement counts", full, nil, 0, "Requirements: 1 passing, 0 failing, 1 unverified"},
		{"gate passes when nothing fails", full, []string{"--gate"}, 0, ""},
		{"strict fails on the unverified requirement", full, []string{"--strict"}, 1, "UNVERIFIED requirements of user-auth (1):\n  Password reset"},
		{"failing without a gate still exits 0", failing, nil, 0, "FAILING  user-auth"},
		{"gate fails on a failing requirement", failing, []string{"--gate"}, 1, `requirement "Login"`},
		{"no markers", map[string]string{"openspec/specs/user-auth/spec.md": authSpec, "junit.xml": junitPass}, nil, 0, "No test is linked to a spec yet"},
		{"reports only", map[string]string{"junit.xml": junitPass}, nil, 0, "Tests:        1 passed, 0 failed, 0 skipped"},
		{"specs only", map[string]string{"openspec/specs/user-auth/spec.md": authSpec}, nil, 0, "Specs:        0 passing, 0 failing, 1 unverified"},
		{"nothing found", map[string]string{"README.md": "x"}, nil, 2, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var out, errW bytes.Buffer
			code := Verify(append([]string{"--dir", verifyRepo(t, c.files)}, c.args...), &out, &errW)
			if code != c.code {
				t.Fatalf("exit %d, want %d\nstdout:\n%s\nstderr:\n%s", code, c.code, out.String(), errW.String())
			}
			if !strings.Contains(out.String(), c.out) {
				t.Fatalf("stdout missing %q:\n%s", c.out, out.String())
			}
		})
	}
}

func TestVerifyNothingFoundNamesLocations(t *testing.T) {
	var out, errW bytes.Buffer
	if code := Verify([]string{"--dir", t.TempDir()}, &out, &errW); code != 2 {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{"openspec", "allure-results", "surefire-reports"} {
		if !strings.Contains(errW.String(), want) {
			t.Errorf("stderr does not name %q: %s", want, errW.String())
		}
	}
}

func TestVerifyExplicitResultsMissing(t *testing.T) {
	var out, errW bytes.Buffer
	root := verifyRepo(t, map[string]string{"openspec/specs/user-auth/spec.md": authSpec})
	if code := Verify([]string{"--dir", root, "--results", filepath.Join(root, "nope")}, &out, &errW); code != 2 {
		t.Fatalf("exit %d, want 2: a path the user named must exist", code)
	}
}

func TestVerifyJSON(t *testing.T) {
	root := verifyRepo(t, map[string]string{
		"openspec/specs/user-auth/spec.md":  authSpec,
		"src/test/java/com/x/AuthTest.java": authTest,
		"junit.xml":                         junitFail,
	})
	var out, errW bytes.Buffer
	if code := Verify([]string{"--dir", root, "--json", "--gate"}, &out, &errW); code != 1 {
		t.Fatalf("exit %d", code)
	}
	var got struct {
		SpecCounts struct{ Failing int }
		Specs      []struct {
			ID           string
			Requirements []struct{ Name, Status string }
		}
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("stdout is not a single JSON document: %v\n%s", err, out.String())
	}
	if got.SpecCounts.Failing != 1 || got.Specs[0].ID != "user-auth" || got.Specs[0].Requirements[0].Status != "failing" {
		t.Fatalf("got %+v", got)
	}
}
