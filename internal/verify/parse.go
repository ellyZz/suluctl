// Package verify answers "which requirements are proven by passing tests"
// from a repository alone: spec documents, @spec markers in test files, and
// test reports. No Sulu instance is involved.
package verify

import (
	"cmp"
	"encoding/json"
	"encoding/xml"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Spec is one spec document. ID is its directory relative to the spec root.
type Spec struct {
	ID           string
	Requirements []string
}

// Marker is one "@spec <id>[#<requirement>]" found in a source file.
type Marker struct {
	File        string // slash-separated, relative to the scanned root
	Line        int
	Spec        string
	Requirement string // empty for a spec-level marker
}

// Test is one reported test. Locators say where it lives (a file path, a
// class or module name) and are what a marked file is matched against.
type Test struct {
	Name     string
	Locators []string
	Status   string // passed | failed | broken | skipped | unknown

	// What a server needs to store the result; verify itself ignores these.
	ID         string // stable identity of the test across runs
	Short      string // display name without the class or module
	HistoryID  string // collapses retries of one test within a run
	Stop       int64  // when the attempt ended (ms); the latest attempt wins
	DurationMs *int64
	Message    string
	Trace      string

	UUID        string // the report's own id for this attempt; containers refer to it
	Start       int64  // when the attempt began (ms since the epoch), 0 if unknown
	Steps       []Step
	Attachments []Attachment
}

// Step is one step of a test or of a fixture, with its own steps and attachments.
type Step struct {
	Name        string
	Status      string // passed | failed | broken | skipped | unknown
	Start, Stop int64
	Message     string
	Trace       string
	Steps       []Step
	Attachments []Attachment
}

// Attachment names a file uploaded beside the report (Source is its file name).
type Attachment struct {
	Name   string `json:"name"`
	Source string `json:"source"`
	Type   string `json:"type"`
}

// Container groups tests (by UUID) under the fixtures that ran around them.
type Container struct {
	UUID     string
	Children []string
	Befores  []Step
	Afters   []Step
}

// SpecRequirement is one "### Requirement:" block of a spec document.
type SpecRequirement struct {
	Name      string
	Body      string // the text before the first scenario
	Scenarios []SpecScenario
}

// SpecScenario is one "#### Scenario:" block of a requirement.
type SpecScenario struct{ Name, Body string }

// ParseSpec splits a spec document into requirements and scenarios. Only the
// two heading forms count, and never inside a fenced code block. A requirement
// ends at the next heading of its level or above; so does a scenario.
func ParseSpec(content string) []SpecRequirement {
	var reqs []SpecRequirement
	var body *string // where plain lines currently go; nil outside any requirement
	fenced := false
	for _, line := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fenced = !fenced
		}
		if !fenced {
			if name, ok := strings.CutPrefix(line, "### Requirement:"); ok {
				reqs = append(reqs, SpecRequirement{Name: strings.TrimSpace(name)})
				body = &reqs[len(reqs)-1].Body
				continue
			}
			if name, ok := strings.CutPrefix(line, "#### Scenario:"); ok && len(reqs) > 0 {
				r := &reqs[len(reqs)-1]
				r.Scenarios = append(r.Scenarios, SpecScenario{Name: strings.TrimSpace(name)})
				body = &r.Scenarios[len(r.Scenarios)-1].Body
				continue
			}
			if level := headingLevel(line); level > 0 && level <= 3 {
				body = nil // a heading that closes the requirement
			} else if level == 4 && len(reqs) > 0 {
				body = nil // a non-scenario heading closes the scenario
			}
		}
		if body != nil {
			*body += line + "\n"
		}
	}
	for i := range reqs {
		reqs[i].Body = strings.TrimSpace(reqs[i].Body)
		for j := range reqs[i].Scenarios {
			reqs[i].Scenarios[j].Body = strings.TrimSpace(reqs[i].Scenarios[j].Body)
		}
	}
	return reqs
}

func headingLevel(line string) int {
	n := 0
	for n < len(line) && line[n] == '#' {
		n++
	}
	if n == 0 || n >= len(line) || line[n] != ' ' {
		return 0
	}
	return n
}

// ParseSpecs reads every spec.md under root.
func ParseSpecs(root string) ([]Spec, error) {
	var specs []Spec
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != "spec.md" {
			return err
		}
		// A spec.md that is a symlink could point anywhere on the machine, and
		// sync sends spec contents to a server. Only real files are specs.
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		spec := Spec{ID: filepath.ToSlash(rel)}
		for _, r := range ParseSpec(string(data)) {
			spec.Requirements = append(spec.Requirements, r.Name)
		}
		specs = append(specs, spec)
		return nil
	})
	sort.Slice(specs, func(i, j int) bool { return specs[i].ID < specs[j].ID })
	return specs, err
}

var (
	markerRe = regexp.MustCompile(`@spec\s+([A-Za-z0-9_./-]+)(?:#(.+))?`)
	// Source files only: spec documents and READMEs quote the marker as an example.
	sourceExt = map[string]bool{".java": true, ".kt": true, ".groovy": true, ".scala": true,
		".py": true, ".ts": true, ".tsx": true, ".js": true, ".jsx": true, ".mjs": true, ".cjs": true,
		".go": true, ".cs": true, ".rb": true, ".php": true, ".rs": true, ".swift": true}
	skipDirs = map[string]bool{"node_modules": true, "vendor": true, "build": true, "target": true,
		"dist": true, "out": true, "__pycache__": true, "venv": true}
)

// ScanMarkers finds @spec markers in source files under root.
func ScanMarkers(root string) ([]Marker, error) {
	var markers []Marker
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable entry — skip, as scan.walkDir does
		}
		if d.IsDir() {
			if path != root && (strings.HasPrefix(d.Name(), ".") || skipDirs[d.Name()]) {
				return filepath.SkipDir
			}
			return nil
		}
		if !sourceExt[filepath.Ext(path)] {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil || !strings.Contains(string(data), "@spec") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		for i, line := range strings.Split(string(data), "\n") {
			m := markerRe.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			req := strings.TrimSpace(m[2])
			req = strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(req, "*/"), "-->"))
			markers = append(markers, Marker{File: filepath.ToSlash(rel), Line: i + 1, Spec: m[1], Requirement: req})
		}
		return nil
	})
	return markers, err
}

type junitSuite struct {
	Suites []junitSuite `xml:"testsuite"`
	Cases  []struct {
		Classname string        `xml:"classname,attr"`
		Name      string        `xml:"name,attr"`
		File      string        `xml:"file,attr"`
		Time      string        `xml:"time,attr"`
		Failure   *junitProblem `xml:"failure"`
		Error     *junitProblem `xml:"error"`
		Skipped   *struct{}     `xml:"skipped"`
	} `xml:"testcase"`
}

type junitProblem struct {
	Message string `xml:"message,attr"`
	Text    string `xml:",chardata"`
}

func (s junitSuite) tests() []Test {
	var out []Test
	for _, c := range s.Cases {
		t := Test{Name: c.Name, Short: c.Name, Locators: []string{c.File, c.Classname}, Status: "passed"}
		if c.Classname != "" {
			t.Name = c.Classname + "." + c.Name
		}
		t.ID, t.HistoryID = t.Name, t.Name
		switch problem := cmp.Or(c.Failure, c.Error); {
		case c.Failure != nil:
			t.Status = "failed"
			t.Message, t.Trace = problem.Message, strings.TrimSpace(problem.Text)
		case c.Error != nil:
			t.Status = "broken"
			t.Message, t.Trace = problem.Message, strings.TrimSpace(problem.Text)
		case c.Skipped != nil:
			t.Status = "skipped"
		}
		if secs, err := strconv.ParseFloat(c.Time, 64); err == nil {
			ms := int64(secs * 1000)
			t.DurationMs = &ms
		}
		out = append(out, t)
	}
	for _, sub := range s.Suites {
		out = append(out, sub.tests()...)
	}
	return out
}

type allureStep struct {
	Name    string `json:"name"`
	Status  string `json:"status"`
	Start   int64  `json:"start"`
	Stop    int64  `json:"stop"`
	Details struct {
		Message string `json:"message"`
		Trace   string `json:"trace"`
	} `json:"statusDetails"`
	Steps       []allureStep `json:"steps"`
	Attachments []Attachment `json:"attachments"`
}

func allureStatus(s string) string {
	switch s {
	case "passed", "failed", "broken", "skipped":
		return s
	}
	return "unknown"
}

func toSteps(in []allureStep) []Step {
	var out []Step
	for _, s := range in {
		out = append(out, Step{Name: s.Name, Status: allureStatus(s.Status), Start: s.Start, Stop: s.Stop,
			Message: s.Details.Message, Trace: s.Details.Trace, Steps: toSteps(s.Steps), Attachments: s.Attachments})
	}
	return out
}

// ParseContainer reads an allure *-container.json.
func ParseContainer(data []byte) (Container, bool) {
	var c struct {
		UUID     string       `json:"uuid"`
		Children []string     `json:"children"`
		Befores  []allureStep `json:"befores"`
		Afters   []allureStep `json:"afters"`
	}
	if json.Unmarshal(data, &c) != nil {
		return Container{}, false
	}
	return Container{UUID: c.UUID, Children: c.Children, Befores: toSteps(c.Befores), Afters: toSteps(c.Afters)}, true
}

type allureResult struct {
	UUID        string       `json:"uuid"`
	Steps       []allureStep `json:"steps"`
	Attachments []Attachment `json:"attachments"`
	Name        string       `json:"name"`
	FullName    string       `json:"fullName"`
	Status      string       `json:"status"`
	Start       int64        `json:"start"`
	Stop        int64        `json:"stop"`
	HistoryID   string       `json:"historyId"`
	Details     struct {
		Message string `json:"message"`
		Trace   string `json:"trace"`
	} `json:"statusDetails"`
	Labels []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"labels"`
}

func (r allureResult) test() Test {
	container, _, _ := strings.Cut(r.FullName, "#")
	loc := []string{container}
	id := cmp.Or(r.FullName, r.Name)
	for _, l := range r.Labels {
		switch l.Name {
		case "testClass", "package":
			loc = append(loc, l.Value)
		case "sulu_id": // the adapter's explicit link to a test case wins over the generated name
			if strings.TrimSpace(l.Value) != "" {
				id = l.Value
			}
		}
	}
	name := cmp.Or(r.FullName, r.Name)
	t := Test{Name: name, ID: id, Short: cmp.Or(r.Name, name), Locators: loc, Status: allureStatus(r.Status),
		HistoryID: cmp.Or(r.HistoryID, r.FullName+"\x00"+r.Name), Stop: r.Stop, Start: r.Start,
		Message: r.Details.Message, Trace: r.Details.Trace,
		UUID: r.UUID, Steps: toSteps(r.Steps), Attachments: r.Attachments}
	if r.Stop >= r.Start && r.Start > 0 {
		ms := r.Stop - r.Start
		t.DurationMs = &ms
	}
	return t
}

// ParseFile reads one report file: JUnit XML (*.xml) or an allure result
// (*-result.json), which carry tests, or an allure container or attachment,
// which are only named. Kind is "" for anything else, including XML that is
// not a JUnit report.
func ParseFile(name string, data []byte) (kind string, tests []Test) {
	switch {
	case strings.HasSuffix(name, ".xml"):
		var suite junitSuite
		if xml.Unmarshal(data, &suite) == nil {
			if tests = suite.tests(); len(tests) > 0 {
				return "JUNIT_XML", tests
			}
		}
	case strings.HasSuffix(name, "-result.json"):
		var r allureResult
		if json.Unmarshal(data, &r) == nil {
			return "ALLURE_RESULT", []Test{r.test()}
		}
	case strings.HasSuffix(name, "-container.json"):
		return "ALLURE_CONTAINER", nil
	case strings.Contains(name, "-attachment"):
		return "ALLURE_ATTACHMENT", nil
	}
	return "", nil
}

// ParseReports reads report files; anything that is not a report is ignored.
// An allure test reported more than once (retries) counts once, with its
// latest attempt.
func ParseReports(files []string) ([]Test, error) {
	var tests []Test
	latest := map[string]Test{}
	for _, path := range files {
		if !strings.HasSuffix(path, ".xml") && !strings.HasSuffix(path, "-result.json") {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		kind, parsed := ParseFile(path, data)
		if kind != "ALLURE_RESULT" {
			tests = append(tests, parsed...)
			continue
		}
		if prev, ok := latest[parsed[0].HistoryID]; !ok || parsed[0].Stop >= prev.Stop {
			latest[parsed[0].HistoryID] = parsed[0]
		}
	}
	keys := make([]string, 0, len(latest))
	for k := range latest {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		tests = append(tests, latest[k])
	}
	return tests, nil
}
