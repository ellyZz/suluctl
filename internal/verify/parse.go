// Package verify answers "which requirements are proven by passing tests"
// from a repository alone: spec documents, @spec markers in test files, and
// test reports. No Sulu instance is involved.
package verify

import (
	"bufio"
	"encoding/json"
	"encoding/xml"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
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
	Status   string // passed | failed | skipped | unknown
}

// ParseSpecs reads every spec.md under root. Requirements are the
// "### Requirement: <name>" headings outside fenced code blocks.
func ParseSpecs(root string) ([]Spec, error) {
	var specs []Spec
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != "spec.md" {
			return err
		}
		rel, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		spec := Spec{ID: filepath.ToSlash(rel)}
		fenced := false
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(strings.TrimSpace(line), "```") {
				fenced = !fenced
				continue
			}
			if name, ok := strings.CutPrefix(line, "### Requirement:"); ok && !fenced {
				spec.Requirements = append(spec.Requirements, strings.TrimSpace(name))
			}
		}
		specs = append(specs, spec)
		return sc.Err()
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
		Classname string    `xml:"classname,attr"`
		Name      string    `xml:"name,attr"`
		File      string    `xml:"file,attr"`
		Failure   *struct{} `xml:"failure"`
		Error     *struct{} `xml:"error"`
		Skipped   *struct{} `xml:"skipped"`
	} `xml:"testcase"`
}

func (s junitSuite) tests() []Test {
	var out []Test
	for _, c := range s.Cases {
		status := "passed"
		switch {
		case c.Failure != nil || c.Error != nil:
			status = "failed"
		case c.Skipped != nil:
			status = "skipped"
		}
		name := c.Name
		if c.Classname != "" {
			name = c.Classname + "." + c.Name
		}
		out = append(out, Test{Name: name, Locators: []string{c.File, c.Classname}, Status: status})
	}
	for _, sub := range s.Suites {
		out = append(out, sub.tests()...)
	}
	return out
}

type allureResult struct {
	Name      string `json:"name"`
	FullName  string `json:"fullName"`
	Status    string `json:"status"`
	Stop      int64  `json:"stop"`
	HistoryID string `json:"historyId"`
	Labels    []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"labels"`
}

// ParseReports reads JUnit XML (*.xml) and allure-results (*-result.json)
// files; anything else is ignored. An allure test reported more than once
// (retries) counts once, with its latest attempt.
func ParseReports(files []string) ([]Test, error) {
	var tests []Test
	latest := map[string]allureResult{}
	for _, path := range files {
		switch {
		case strings.HasSuffix(path, ".xml"):
			data, err := os.ReadFile(path)
			if err != nil {
				return nil, err
			}
			var suite junitSuite
			if xml.Unmarshal(data, &suite) == nil { // not JUnit XML — ignore
				tests = append(tests, suite.tests()...)
			}
		case strings.HasSuffix(path, "-result.json"):
			data, err := os.ReadFile(path)
			if err != nil {
				return nil, err
			}
			var r allureResult
			if json.Unmarshal(data, &r) != nil {
				continue
			}
			key := r.HistoryID
			if key == "" {
				key = r.FullName + "\x00" + r.Name
			}
			if prev, ok := latest[key]; !ok || r.Stop >= prev.Stop {
				latest[key] = r
			}
		}
	}
	keys := make([]string, 0, len(latest))
	for k := range latest {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		r := latest[k]
		status := "unknown"
		switch r.Status {
		case "passed", "skipped":
			status = r.Status
		case "failed", "broken":
			status = "failed"
		}
		container, _, _ := strings.Cut(r.FullName, "#")
		loc := []string{container}
		for _, l := range r.Labels {
			if l.Name == "testClass" || l.Name == "package" {
				loc = append(loc, l.Value)
			}
		}
		name := r.FullName
		if name == "" {
			name = r.Name
		}
		tests = append(tests, Test{Name: name, Locators: loc, Status: status})
	}
	return tests, nil
}
