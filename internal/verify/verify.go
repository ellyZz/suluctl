package verify

import (
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strings"
)

const (
	Passing    = "passing"
	Failing    = "failing"
	Unverified = "unverified"
)

type Counts struct {
	Passing    int `json:"passing"`
	Failing    int `json:"failing"`
	Unverified int `json:"unverified"`
}

func (c *Counts) add(status string) {
	switch status {
	case Passing:
		c.Passing++
	case Failing:
		c.Failing++
	default:
		c.Unverified++
	}
}

type Requirement struct {
	Name        string   `json:"name"`
	Status      string   `json:"status"`
	Tests       int      `json:"tests"`
	FailedTests []string `json:"failedTests,omitempty"`
	// SkippedTests explains an unverified item that does have tests.
	SkippedTests []string `json:"skippedTests,omitempty"`
}

type SpecResult struct {
	ID           string   `json:"id"`
	Status       string   `json:"status"`
	Tests        int      `json:"tests"`
	FailedTests  []string `json:"failedTests,omitempty"`
	SkippedTests []string `json:"skippedTests,omitempty"`
	// RequirementMarkers is false when every marker names only the spec: its
	// requirements then carry no evidence of their own.
	RequirementMarkers bool          `json:"requirementMarkers"`
	Requirements       []Requirement `json:"requirements"`
}

type Result struct {
	Specs            []SpecResult   `json:"specs"`
	SpecCounts       Counts         `json:"specCounts"`
	RequirementCount Counts         `json:"requirementCounts"`
	Tests            map[string]int `json:"tests"`
	Markers          int            `json:"markers"`
	MarkerErrors     []string       `json:"markerErrors,omitempty"`
	UnmatchedFiles   []string       `json:"unmatchedFiles,omitempty"`
}

// Failed reports whether a gate should fail: any failing item or bad marker,
// and with strict also anything unverified.
func (r Result) Failed(strict bool) bool {
	if r.SpecCounts.Failing > 0 || r.RequirementCount.Failing > 0 || len(r.MarkerErrors) > 0 {
		return true
	}
	return strict && (r.SpecCounts.Unverified > 0 || r.RequirementCount.Unverified > 0)
}

var lineColRe = regexp.MustCompile(`(:\d+)+$`)

func normalize(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

// segments turns a file path, class name or module name into comparable
// parts: "src/test/java/com/x/AuthTest.java" and "com.x.AuthTest$Inner" both
// end in [com x AuthTest].
func segments(locator string) []string {
	locator = strings.ReplaceAll(locator, "\\", "/")
	locator = lineColRe.ReplaceAllString(locator, "") // "auth.spec.ts:28:1"
	if sourceExt[path.Ext(locator)] {
		locator = strings.TrimSuffix(locator, path.Ext(locator))
	}
	locator, _, _ = strings.Cut(locator, "$")
	return strings.FieldsFunc(locator, func(r rune) bool { return r == '/' || r == '.' })
}

// overlap is the longest tail of file that appears as a contiguous run in
// test. The tail must cover the whole base name (baseLen parts: "auth.spec.ts"
// is two), or "a.spec.ts" would match every other ".spec" file. 0 means the
// test is not from the file.
func overlap(file, test []string, baseLen int) int {
	for k := min(len(file), len(test)); k >= max(baseLen, 1); k-- {
		tail := file[len(file)-k:]
		for i := 0; i+k <= len(test); i++ {
			if strings.Join(test[i:i+k], "\x00") == strings.Join(tail, "\x00") {
				return k
			}
		}
	}
	return 0
}

// statusOf mirrors the server rule: failing if any linked test failed,
// passing only if every one passed, otherwise unverified.
func statusOf(tests []Test) (status string, failed, skipped []string) {
	for _, t := range tests {
		switch t.Status {
		case "failed", "broken":
			failed = append(failed, t.Name)
		case "passed":
		default: // skipped or unknown: proves nothing
			skipped = append(skipped, t.Name)
		}
	}
	switch {
	case len(failed) > 0:
		return Failing, failed, skipped
	case len(tests) > 0 && len(skipped) == 0:
		return Passing, nil, nil
	}
	return Unverified, nil, skipped
}

// Compute links tests to specs and requirements through the markers.
func Compute(specs []Spec, markers []Marker, tests []Test) Result {
	res := Result{Tests: map[string]int{}, Markers: len(markers)}
	for _, t := range tests {
		res.Tests[t.Status]++
	}

	// Which marked files does each test come from? The closest path match wins.
	// shortcut: matching is by name, so two files with the same base name in
	// different directories can both claim a test whose report carries no
	// directory; upgrade when a report format gives a reliable source path.
	fileSegs, baseLen := map[string][]string{}, map[string]int{}
	for _, m := range markers {
		fileSegs[m.File] = segments(m.File)
		baseLen[m.File] = len(segments(path.Base(m.File)))
	}
	byFile := map[string][]Test{}
	for _, t := range tests {
		best, owners := 0, []string(nil)
		for file, fs := range fileSegs {
			score := 0
			for _, loc := range t.Locators {
				score = max(score, overlap(fs, segments(loc), baseLen[file]))
			}
			if score > best {
				best, owners = score, []string{file}
			} else if score == best && score > 0 {
				owners = append(owners, file)
			}
		}
		for _, f := range owners {
			byFile[f] = append(byFile[f], t)
		}
	}
	for file := range fileSegs {
		if len(byFile[file]) == 0 {
			res.UnmatchedFiles = append(res.UnmatchedFiles, file)
		}
	}
	sort.Strings(res.UnmatchedFiles)

	known := map[string]map[string]string{} // spec id → normalized requirement → name
	for _, s := range specs {
		known[s.ID] = map[string]string{}
		for _, r := range s.Requirements {
			known[s.ID][normalize(r)] = r
		}
	}
	specTests := map[string][]Test{}
	reqTests := map[string]map[string][]Test{}
	linked := map[string]bool{} // a file's tests count once per spec and per requirement
	for _, m := range markers {
		reqs, ok := known[m.Spec]
		if !ok {
			res.MarkerErrors = append(res.MarkerErrors, fmt.Sprintf("%s:%d: unknown spec %q", m.File, m.Line, m.Spec))
			continue
		}
		if key := m.Spec + "\x00" + m.File; !linked[key] {
			linked[key] = true
			specTests[m.Spec] = append(specTests[m.Spec], byFile[m.File]...)
		}
		if m.Requirement == "" {
			continue
		}
		name, ok := reqs[normalize(m.Requirement)]
		if !ok {
			res.MarkerErrors = append(res.MarkerErrors, fmt.Sprintf("%s:%d: unknown requirement %q in spec %q", m.File, m.Line, m.Requirement, m.Spec))
			continue
		}
		if reqTests[m.Spec] == nil {
			reqTests[m.Spec] = map[string][]Test{}
		}
		if key := m.Spec + "\x00" + name + "\x00" + m.File; !linked[key] {
			linked[key] = true
			reqTests[m.Spec][name] = append(reqTests[m.Spec][name], byFile[m.File]...)
		}
	}

	for _, s := range specs {
		sr := SpecResult{ID: s.ID, Tests: len(specTests[s.ID]), RequirementMarkers: len(reqTests[s.ID]) > 0, Requirements: []Requirement{}}
		sr.Status, sr.FailedTests, sr.SkippedTests = statusOf(specTests[s.ID])
		res.SpecCounts.add(sr.Status)
		for _, name := range s.Requirements {
			r := Requirement{Name: name, Tests: len(reqTests[s.ID][name])}
			r.Status, r.FailedTests, r.SkippedTests = statusOf(reqTests[s.ID][name])
			res.RequirementCount.add(r.Status)
			sr.Requirements = append(sr.Requirements, r)
		}
		res.Specs = append(res.Specs, sr)
	}
	return res
}

// Print writes the human-readable summary.
func (r Result) Print(w io.Writer) {
	fmt.Fprintf(w, "Tests:        %d passed, %d failed, %d skipped\n", r.Tests["passed"], r.Tests["failed"]+r.Tests["broken"], r.Tests["skipped"]+r.Tests["unknown"])
	if len(r.Specs) == 0 {
		return
	}
	fmt.Fprintf(w, "Specs:        %d passing, %d failing, %d unverified\n", r.SpecCounts.Passing, r.SpecCounts.Failing, r.SpecCounts.Unverified)
	fmt.Fprintf(w, "Requirements: %d passing, %d failing, %d unverified\n", r.RequirementCount.Passing, r.RequirementCount.Failing, r.RequirementCount.Unverified)

	if r.Markers == 0 {
		fmt.Fprint(w, "\nNo test is linked to a spec yet. Add a comment to a test file:\n"+
			"  @spec <spec-id>                 the file's tests verify that spec\n"+
			"  @spec <spec-id>#<requirement>   ...or one requirement of it\n")
		return
	}
	var unverified []string
	for _, s := range r.Specs {
		if s.Status == Failing {
			fmt.Fprintf(w, "\nFAILING  %s\n", s.ID)
			for _, req := range s.Requirements {
				if req.Status == Failing {
					fmt.Fprintf(w, "  requirement %q\n", req.Name)
				}
			}
			for _, t := range s.FailedTests {
				fmt.Fprintf(w, "  test %s\n", t)
			}
		}
		if s.Status == Unverified {
			unverified = append(unverified, s.ID)
		}
	}
	if len(unverified) > 0 {
		fmt.Fprintf(w, "\nUNVERIFIED specs (%d): %s\n", len(unverified), strings.Join(unverified, ", "))
	}
	for _, s := range r.Specs {
		if s.Status == Unverified && len(s.SkippedTests) > 0 {
			fmt.Fprintf(w, "  %s: %d of %d linked tests skipped — a skipped test proves nothing:\n    %s\n", s.ID, len(s.SkippedTests), s.Tests, strings.Join(s.SkippedTests, "\n    "))
		}
	}
	for _, s := range r.Specs {
		if !s.RequirementMarkers {
			continue
		}
		var names []string
		for _, req := range s.Requirements {
			if req.Status == Unverified {
				names = append(names, req.Name)
			}
		}
		if len(names) > 0 {
			fmt.Fprintf(w, "\nUNVERIFIED requirements of %s (%d):\n  %s\n", s.ID, len(names), strings.Join(names, "\n  "))
		}
	}
	if n := countSpecLevelOnly(r); n > 0 {
		fmt.Fprintf(w, "\n%d verified spec(s) have only spec-level markers; narrow a marker with #<requirement> to get requirement status.\n", n)
	}
	if len(r.MarkerErrors) > 0 {
		fmt.Fprintf(w, "\nMARKER ERRORS\n  %s\n", strings.Join(r.MarkerErrors, "\n  "))
	}
	if len(r.UnmatchedFiles) > 0 {
		fmt.Fprintf(w, "\nMARKED BUT NOT IN ANY REPORT (tests not run, or this report format does not say where a test lives)\n  %s\n", strings.Join(r.UnmatchedFiles, "\n  "))
	}
}

func countSpecLevelOnly(r Result) int {
	n := 0
	for _, s := range r.Specs {
		if s.Tests > 0 && !s.RequirementMarkers {
			n++
		}
	}
	return n
}
