package cmd

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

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
	var dir, specsDir string
	var results stringList
	var asJSON, gate, strict bool

	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	fs.SetOutput(errW)
	fs.StringVar(&dir, "dir", ".", "repository root: test files are scanned for @spec markers here")
	fs.StringVar(&specsDir, "specs", "", "spec directory (default <dir>/openspec/specs)")
	fs.Var(&results, "results", "test report directory, file, or glob (repeatable; default: conventional locations under <dir>)")
	fs.BoolVar(&asJSON, "json", false, "print the summary as JSON")
	fs.BoolVar(&gate, "gate", false, "exit 1 when a spec or requirement is failing or a marker is wrong")
	fs.BoolVar(&strict, "strict", false, "like --gate, and also exit 1 when anything is unverified")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if specsDir == "" {
		specsDir = filepath.Join(dir, "openspec", "specs")
	}

	var specs []verify.Spec
	if _, err := os.Stat(specsDir); err == nil {
		if specs, err = verify.ParseSpecs(specsDir); err != nil {
			fmt.Fprintln(errW, err)
			return 2
		}
	}

	explicit := len(results) > 0
	if !explicit {
		for _, rel := range defaultResults {
			results = append(results, filepath.Join(dir, rel))
		}
	}
	var files, used []string
	for _, r := range results {
		found, err := scan.Collect(r)
		if err != nil {
			if explicit {
				fmt.Fprintln(errW, err)
				return 2
			}
			continue // a default location that does not exist here
		}
		used = append(used, r)
		files = append(files, paths(found)...)
	}
	if len(specs) == 0 && len(files) == 0 {
		fmt.Fprintf(errW, "nothing to verify: no specs in %s and no test reports in %s\n", specsDir, strings.Join(results, ", "))
		return 2
	}

	tests, err := verify.ParseReports(files)
	if err != nil {
		fmt.Fprintln(errW, err)
		return 2
	}
	markers, err := verify.ScanMarkers(dir)
	if err != nil {
		fmt.Fprintln(errW, err)
		return 2
	}
	res := verify.Compute(specs, markers, tests)

	// Diagnostics go to stderr so --json leaves stdout a single document.
	fmt.Fprintf(errW, "specs: %s (%d found)\nreports: %s\n", specsDir, len(specs), orNone(used))
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res); err != nil {
			fmt.Fprintln(errW, err)
			return 2
		}
	} else {
		res.Print(out)
	}
	if (gate || strict) && res.Failed(strict) {
		return 1
	}
	return 0
}

func orNone(s []string) string {
	if len(s) == 0 {
		return "none found"
	}
	return strings.Join(s, ", ")
}
