package verify

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// HistoryFile is where runs are kept, relative to the repository root.
const HistoryFile = ".suluctl/history.jsonl"

const keptRuns = 50

// Run is one line of the history file.
type Run struct {
	Time         time.Time         `json:"time"`
	Reports      time.Time         `json:"reports"` // newest report file, tells a new test run from a repeated command
	Specs        Counts            `json:"specs"`
	Requirements Counts            `json:"requirements"`
	Statuses     map[string]string `json:"statuses"` // "spec" or "spec#requirement" → status
}

// History is what changed since the previous run. Items are written the way a
// marker names them: "spec" or "spec#requirement".
type History struct {
	PreviousRun      *time.Time `json:"previousRun"` // nil: there is no earlier run
	BecameFailing    []string   `json:"becameFailing"`
	BecamePassing    []string   `json:"becamePassing"`
	NoLongerVerified []string   `json:"noLongerVerified"` // had a verdict, now has no evidence
	Problem          string     `json:"problem,omitempty"`
	Runs             []Run      `json:"-"` // oldest first, this run last
}

func (r Result) statuses() (keys []string, status map[string]string) {
	status = map[string]string{}
	for _, s := range r.Specs {
		keys = append(keys, s.ID)
		status[s.ID] = s.Status
		for _, req := range s.Requirements {
			key := s.ID + "#" + req.Name
			keys = append(keys, key)
			status[key] = req.Status
		}
	}
	return keys, status
}

// Record compares the result with the previous run and adds it to the history
// in dir. Repeating the command on the same reports with the same outcome is
// not a new run: it shows the same changes again. A history that cannot be
// read or written is described in Problem and never stops the summary.
func Record(dir string, now, reports time.Time, res Result) History {
	h := History{BecameFailing: []string{}, BecamePassing: []string{}, NoLongerVerified: []string{}}
	file := filepath.Join(dir, filepath.FromSlash(HistoryFile))
	earlier, err := readRuns(file)
	var damaged *damagedError
	canWrite := err == nil
	switch {
	case errors.As(err, &damaged):
		aside := strings.TrimSuffix(file, ".jsonl") + ".damaged.jsonl"
		if mv := os.Rename(file, aside); mv != nil {
			h.Problem = fmt.Sprintf("%s is damaged (%v) and could not be moved aside: %v", file, err, mv)
		} else {
			canWrite = true
			h.Problem = fmt.Sprintf("%s is damaged (%v); it was moved to %s and a new history was started", file, err, aside)
		}
	case err != nil:
		h.Problem = fmt.Sprintf("cannot read the run history: %v", err)
	}

	keys, status := res.statuses()
	run := Run{Time: now.UTC().Truncate(time.Second), Reports: reports.UTC(), Specs: res.SpecCounts, Requirements: res.RequirementCount, Statuses: status}
	repeated := false
	if n := len(earlier); n > 0 && earlier[n-1].Reports.Equal(run.Reports) && maps.Equal(earlier[n-1].Statuses, status) {
		run, earlier, repeated = earlier[n-1], earlier[:n-1], true
	}
	h.Runs = append(earlier, run)
	if len(h.Runs) > keptRuns {
		h.Runs = h.Runs[len(h.Runs)-keptRuns:]
	}
	if n := len(earlier); n > 0 {
		prev := earlier[n-1]
		h.PreviousRun = &prev.Time
		for _, key := range keys {
			was, is := prev.Statuses[key], status[key]
			switch {
			case is == was:
			case is == Failing:
				h.BecameFailing = append(h.BecameFailing, key)
			case is == Passing:
				h.BecamePassing = append(h.BecamePassing, key)
			case was != "": // "" is an item the previous run did not have
				h.NoLongerVerified = append(h.NoLongerVerified, key)
			}
		}
	}
	if canWrite && !repeated {
		if err := writeRuns(file, h.Runs); err != nil {
			h.Problem = strings.TrimPrefix(h.Problem+"; ", "; ") + fmt.Sprintf("cannot save the run history: %v", err)
		}
	}
	return h
}

type damagedError struct {
	line int
	err  error
}

func (e *damagedError) Error() string { return fmt.Sprintf("line %d: %v", e.line, e.err) }

func readRuns(file string) ([]Run, error) {
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var runs []Run
	for i, line := range bytes.Split(data, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var run Run
		if err := json.Unmarshal(line, &run); err != nil {
			return nil, &damagedError{i + 1, err}
		}
		if run.Statuses == nil {
			return nil, &damagedError{i + 1, errors.New("not a recorded run")}
		}
		runs = append(runs, run)
	}
	return runs, nil
}

func writeRuns(file string, runs []Run) error {
	var lines bytes.Buffer
	enc := json.NewEncoder(&lines)
	for _, run := range runs {
		if err := enc.Encode(run); err != nil {
			return err
		}
	}
	return WriteState(file, lines.Bytes())
}

// WriteState replaces a file in the .suluctl directory in one step, so an
// interrupted command cannot leave half of it.
func WriteState(file string, data []byte) error {
	dir := filepath.Dir(file)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// The directory ignores itself: a file that changes on every run must not
	// show up in commits, and the repository's own .gitignore is not ours.
	ignore := filepath.Join(dir, ".gitignore")
	if _, err := os.Stat(ignore); errors.Is(err, fs.ErrNotExist) {
		if err := os.WriteFile(ignore, []byte("*\n"), 0o644); err != nil {
			return err
		}
	}
	tmp, err := os.CreateTemp(dir, "write-*.tmp")
	if err != nil {
		return err
	}
	err = tmp.Chmod(0o644) // CreateTemp makes it private; a CI cache may be read by another user
	_, werr := tmp.Write(data)
	if err = errors.Join(err, werr, tmp.Close()); err == nil {
		err = os.Rename(tmp.Name(), file)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}

// Print writes what changed, after Result.Print.
func (h History) Print(w io.Writer) {
	if h.PreviousRun == nil {
		fmt.Fprint(w, "\nNo earlier run to compare with.\n")
		return
	}
	when := h.PreviousRun.Local().Format("2006-01-02 15:04")
	if !h.Changed() {
		fmt.Fprintf(w, "\nNothing changed since the previous run (%s).\n", when)
		return
	}
	fmt.Fprintf(w, "\nSINCE THE PREVIOUS RUN (%s)\n", when)
	for _, group := range []struct {
		label string
		items []string
	}{{"now failing", h.BecameFailing}, {"now passing", h.BecamePassing}, {"no longer verified", h.NoLongerVerified}} {
		if len(group.items) > 0 {
			fmt.Fprintf(w, "  %s:\n    %s\n", group.label, strings.Join(group.items, "\n    "))
		}
	}
}

// Changed reports whether any item differs from the previous run.
func (h History) Changed() bool {
	return len(h.BecameFailing)+len(h.BecamePassing)+len(h.NoLongerVerified) > 0
}
