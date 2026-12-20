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
	"strings"
	"time"

	"github.com/ellyZz/suluctl/internal/scan"
	"github.com/ellyZz/suluctl/internal/verify"
)

// Where test tools write reports by default, relative to --dir.
var defaultResults = []string{
	"allure-results", "build/allure-results", "target/allure-results",
	"build/test-results", "target/surefire-reports", "test-results", "junit.xml",
}

// Verify implements `suluctl verify`: the verification summary computed from
// the repository alone, with no Sulu instance. Exit code: 0 = computed,
// 1 = gate failed, 2 = usage error or nothing to verify.
func Verify(args []string, out, errW io.Writer) int {
	var dir, specsDir, htmlFile string
	var results stringList
	var asJSON, gate, strict bool

	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	fs.SetOutput(errW)
	fs.StringVar(&dir, "dir", ".", "repository root: test files are scanned for @spec markers here")
	fs.StringVar(&specsDir, "specs", "", "spec directory (default <dir>/openspec/specs)")
	fs.Var(&results, "results", "test report directory, file, or glob (repeatable; default: conventional locations under <dir>)")
	fs.BoolVar(&asJSON, "json", false, "print the summary as JSON")
	fs.StringVar(&htmlFile, "html", "", "also write the summary to this file as one self-contained page")
	fs.BoolVar(&gate, "gate", false, "exit 1 when a spec or requirement is failing or a marker is wrong")
	fs.BoolVar(&strict, "strict", false, "like --gate, and also exit 1 when anything is unverified")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	repo, code := gather(dir, specsDir, results, errW)
	if code != 0 {
		return code
	}
	res := verify.Compute(repo.specs, repo.markers, repo.tests)

	// Diagnostics go to stderr so --json leaves stdout a single document.
	repo.describe(errW)
	now := time.Now()
	var history verify.History
	if len(res.Specs) > 0 { // without specs there is no status to compare
		history = verify.Record(dir, now, repo.newestReport(), res)
	}
	if history.Problem != "" {
		fmt.Fprintln(errW, "history:", history.Problem)
	}
	if htmlFile != "" {
		if err := writeHTML(htmlFile, dir, now, res, history); err != nil {
			fmt.Fprintln(errW, "html:", err)
			return 2
		}
		fmt.Fprintln(errW, "html:", htmlFile)
	}
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(struct {
			verify.Result
			History verify.History `json:"history"`
		}{res, history}); err != nil {
			fmt.Fprintln(errW, err)
			return 2
		}
	} else {
		res.Print(out)
		if len(res.Specs) > 0 {
			history.Print(out)
		}
	}
	if (gate || strict) && res.Failed(strict) {
		return 1
	}
	return 0
}

// repository is what verify and sync read from a working tree.
type repository struct {
	dir, specsDir string
	specs         []verify.Spec
	files         []scan.FileState // report files
	used          []string         // report locations that existed
	tests         []verify.Test
	markers       []verify.Marker
}

func (r repository) newestReport() time.Time {
	var newest time.Time
	for _, f := range r.files {
		if f.ModTime.After(newest) {
			newest = f.ModTime
		}
	}
	return newest
}

func writeHTML(file, dir string, now time.Time, res verify.Result, history verify.History) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	var page bytes.Buffer
	if err := verify.WriteHTML(&page, filepath.Base(abs), now, res, history); err != nil {
		return err
	}
	return os.WriteFile(file, page.Bytes(), 0o644)
}

func (r repository) describe(w io.Writer) {
	fmt.Fprintf(w, "specs: %s (%d found)\nreports: %s\n", r.specsDir, len(r.specs), orNone(r.used))
}

// gather reads specs, reports and markers. A non-zero code is an exit code:
// the problem has already been printed.
func gather(dir, specsDir string, results stringList, errW io.Writer) (repository, int) {
	repo := repository{dir: dir, specsDir: specsDir}
	if repo.specsDir == "" {
		repo.specsDir = filepath.Join(dir, "openspec", "specs")
	}
	if _, err := os.Stat(repo.specsDir); err == nil {
		if repo.specs, err = verify.ParseSpecs(repo.specsDir); err != nil {
			fmt.Fprintln(errW, err)
			return repo, 2
		}
	}
	explicit := len(results) > 0
	if !explicit {
		for _, rel := range defaultResults {
			results = append(results, filepath.Join(dir, rel))
		}
	}
	for _, r := range results {
		found, err := scan.Collect(r)
		if err != nil {
			if explicit {
				fmt.Fprintln(errW, err)
				return repo, 2
			}
			continue // a default location that does not exist here
		}
		repo.used = append(repo.used, r)
		repo.files = append(repo.files, found...)
	}
	if len(repo.specs) == 0 && len(repo.files) == 0 {
		fmt.Fprintf(errW, "nothing to verify: no specs in %s and no test reports in %s\n", repo.specsDir, strings.Join(results, ", "))
		return repo, 2
	}
	var err error
	if repo.tests, err = verify.ParseReports(paths(repo.files)); err == nil {
		repo.markers, err = verify.ScanMarkers(dir)
	}
	if err != nil {
		fmt.Fprintln(errW, err)
		return repo, 2
	}
	return repo, 0
}

func orNone(s []string) string {
	if len(s) == 0 {
		return "none found"
	}
	return strings.Join(s, ", ")
}
