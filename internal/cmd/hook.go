package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ellyZz/suluctl/internal/verify"
)

// verifyArgsEnv lets a repository adjust the check: --strict, --specs, --results.
const verifyArgsEnv = "SULUCTL_VERIFY_ARGS"

// agentFile remembers, per agent session, what the agent was already sent back for.
const agentFile = ".suluctl/agent.json"

const keptSessions = 20

// Lines of one message; agents and users get the rest from the command itself.
const maxListed = 20

type agentSession struct {
	Told []string  `json:"told"`
	Time time.Time `json:"time"`
}

type problem struct{ key, text string }

// Hook implements `suluctl hook stop`: the check a coding agent runs when it is
// about to finish. It reads the agent's hook event from stdin and answers in the
// agent's JSON format. It always exits 0 once called correctly: the exit code 2
// of verify would be read as "keep working", even for a usage error.
func Hook(args []string, in io.Reader, out, errW io.Writer) int {
	if len(args) != 1 || args[0] != "stop" {
		fmt.Fprintln(errW, "usage: suluctl hook stop  (reads a hook event as JSON on stdin)")
		return 2
	}
	var event struct {
		SessionID      string `json:"session_id"`
		Cwd            string `json:"cwd"`
		PermissionMode string `json:"permission_mode"`
		Continuing     bool   `json:"stop_hook_active"` // the agent is already working because of this check
	}
	if err := json.NewDecoder(in).Decode(&event); err != nil {
		return 0
	}
	if event.PermissionMode == "plan" { // the agent may not change anything yet
		return 0
	}
	say := func(answer map[string]string) int {
		if err := json.NewEncoder(out).Encode(answer); err != nil {
			fmt.Fprintln(errW, err)
		}
		return 0
	}

	root := repoRoot(event.Cwd)
	found, err := agentProblems(root)
	if err != nil {
		return say(map[string]string{"systemMessage": "suluctl could not check the requirements: " + err.Error()})
	}
	if len(found) == 0 {
		return 0
	}

	file := filepath.Join(root, filepath.FromSlash(agentFile))
	sessions := readSessions(file)
	told := sessions[event.SessionID].Told
	if !event.Continuing {
		// A new turn: what has been fixed since may be reported again if it returns.
		// Within one turn the list only grows, so the check cannot go on forever.
		told = slices.DeleteFunc(told, func(key string) bool {
			return !slices.ContainsFunc(found, func(p problem) bool { return p.key == key })
		})
	}
	isNew := false
	for _, p := range found {
		if !slices.Contains(told, p.key) {
			told, isNew = append(told, p.key), true
		}
	}
	if isNew {
		sessions[event.SessionID] = agentSession{Told: told, Time: time.Now().UTC()}
		// Without memory the only safe answer is to send the agent back once per turn.
		if err := writeSessions(file, sessions); err == nil || !event.Continuing {
			return say(map[string]string{"decision": "block", "reason": "suluctl verify: the requirements and the tests do not agree.\n" +
				list(found) + "\n" +
				"Fix the cause, run the tests again so that the reports are current, then check with `suluctl verify --gate`. " +
				"Do not remove a marker, skip a test or weaken it to change a status. " +
				"If this is not part of your task, leave it as it is and tell the user."})
		}
	}
	return say(map[string]string{"systemMessage": "suluctl verify, still open:\n" + list(found)})
}

func list(found []problem) string {
	var b strings.Builder
	for i, p := range found {
		if i == maxListed {
			fmt.Fprintf(&b, "- and %d more, see `suluctl verify`\n", len(found)-i)
			break
		}
		fmt.Fprintf(&b, "- %s\n", p.text)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// repoRoot is the working tree around dir. The agent may have moved into a
// subdirectory or another worktree, so its current directory decides.
func repoRoot(dir string) string {
	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			return d
		}
		if d == filepath.Dir(d) {
			return filepath.Clean(dir)
		}
	}
}

// agentProblems is what `suluctl verify --gate` (or --strict) fails on. A
// repository without specs has none.
func agentProblems(root string) ([]problem, error) {
	var specsDir string
	var results stringList
	var strict bool
	fs := flag.NewFlagSet(verifyArgsEnv, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.BoolVar(&strict, "strict", false, "")
	fs.StringVar(&specsDir, "specs", "", "")
	fs.Var(&results, "results", "")
	if err := fs.Parse(strings.Fields(os.Getenv(verifyArgsEnv))); err != nil {
		return nil, fmt.Errorf("%s: %w", verifyArgsEnv, err)
	}
	if fs.NArg() > 0 {
		return nil, fmt.Errorf("%s: unexpected %q", verifyArgsEnv, fs.Arg(0))
	}
	fromRoot := func(p string) string {
		if p == "" || filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(root, p)
	}
	for i := range results {
		results[i] = fromRoot(results[i])
	}

	var diag bytes.Buffer
	repo, code := gather(root, fromRoot(specsDir), results, &diag)
	if code != 0 && len(repo.specs)+len(repo.files) > 0 {
		return nil, errors.New(strings.TrimSpace(diag.String()))
	}
	if code != 0 || len(repo.specs) == 0 {
		return nil, nil
	}
	return problems(verify.Compute(repo.specs, repo.markers, repo.tests), strict), nil
}

var lineNumberRe = regexp.MustCompile(`:\d+: `)

func problems(res verify.Result, strict bool) []problem {
	var out []problem
	for _, s := range res.Specs {
		named := map[string]bool{} // failing tests a requirement already accounts for
		for _, r := range s.Requirements {
			switch {
			case r.Status == verify.Failing:
				out = append(out, problem{s.ID + "#" + r.Name, fmt.Sprintf("requirement %q of spec %s is failing: %s", r.Name, s.ID, strings.Join(r.FailedTests, ", "))})
				for _, t := range r.FailedTests {
					named[t] = true
				}
			case strict && r.Status == verify.Unverified:
				out = append(out, problem{s.ID + "#" + r.Name, fmt.Sprintf("requirement %q of spec %s is unverified: %s", r.Name, s.ID, why(r.SkippedTests, r.MissingFiles))})
			}
		}
		rest := slices.DeleteFunc(slices.Clone(s.FailedTests), func(t string) bool { return named[t] })
		switch {
		case len(rest) > 0:
			out = append(out, problem{s.ID, fmt.Sprintf("spec %s is failing: %s", s.ID, strings.Join(rest, ", "))})
		case strict && s.Status == verify.Unverified:
			out = append(out, problem{s.ID, fmt.Sprintf("spec %s is unverified: %s", s.ID, why(s.SkippedTests, s.MissingFiles))})
		}
	}
	for _, e := range res.MarkerErrors {
		// The line moves as the agent edits the file; it is still the same mistake.
		out = append(out, problem{lineNumberRe.ReplaceAllString(e, ": "), "wrong marker at " + e})
	}
	return out
}

func why(skipped, missingFiles []string) string {
	var reasons []string
	if len(skipped) > 0 {
		reasons = append(reasons, "skipped "+strings.Join(skipped, ", "))
	}
	if len(missingFiles) > 0 {
		reasons = append(reasons, "no test in the reports from "+strings.Join(missingFiles, ", "))
	}
	if len(reasons) == 0 {
		return "no linked test in the reports"
	}
	return strings.Join(reasons, "; ")
}

// readSessions returns what it can: this file only decides whether an agent is
// reminded again, so a damaged one is the same as none.
func readSessions(file string) map[string]agentSession {
	sessions := map[string]agentSession{}
	if data, err := os.ReadFile(file); err == nil {
		if json.Unmarshal(data, &sessions) != nil || sessions == nil {
			return map[string]agentSession{}
		}
	}
	return sessions
}

func writeSessions(file string, sessions map[string]agentSession) error {
	for len(sessions) > keptSessions {
		oldest := ""
		for id, s := range sessions {
			if oldest == "" || s.Time.Before(sessions[oldest].Time) {
				oldest = id
			}
		}
		delete(sessions, oldest)
	}
	data, err := json.Marshal(sessions)
	if err != nil {
		return err
	}
	return verify.WriteState(file, data)
}
