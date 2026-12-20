package cmd

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const pluginScript = "../../plugin/hooks/check.sh"

// runPlugin runs the hook script with only the given fake suluctl on PATH
// ("" for none) and returns the message shown to the user.
func runPlugin(t *testing.T, event, suluctl, project string) string {
	t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	bin := t.TempDir()
	if grep, err := exec.LookPath("grep"); err == nil {
		if err := os.Symlink(grep, filepath.Join(bin, "grep")); err != nil {
			t.Fatal(err)
		}
	}
	if suluctl != "" {
		if err := os.WriteFile(filepath.Join(bin, "suluctl"), []byte("#!"+sh+"\n"+suluctl), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	c := exec.Command(sh, pluginScript, event)
	c.Env = []string{"PATH=" + bin, "CLAUDE_PROJECT_DIR=" + project}
	out, err := c.Output()
	if err != nil {
		t.Fatalf("%s must always exit 0: %v", event, err)
	}
	if len(out) == 0 {
		return ""
	}
	var a hookAnswer
	if err := json.Unmarshal(out, &a); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	return a.SystemMessage
}

func TestPluginScript(t *testing.T) {
	withSpecs := verifyRepo(t, map[string]string{"openspec/specs/user-auth/spec.md": authSpec})
	const (
		current = "echo '  suluctl hook stop'"
		old     = "echo 'unknown command' >&2; exit 2"
	)
	for _, c := range []struct{ name, event, suluctl, project, want string }{
		{"missing", "start", "", withSpecs, "not installed"},
		{"too old", "start", old, withSpecs, "too old"},
		{"current", "start", current, withSpecs, ""},
		{"missing, nothing to check", "start", "", t.TempDir(), ""},
		{"missing at the end", "stop", "", withSpecs, ""},
		{"too old at the end", "stop", old, withSpecs, ""},
		{"answer is passed on", "stop", `echo '{"systemMessage":"still open"}'`, withSpecs, "still open"},
	} {
		got := runPlugin(t, c.event, c.suluctl, c.project)
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
