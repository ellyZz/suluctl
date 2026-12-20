package verify

import (
	_ "embed"
	"fmt"
	"html/template"
	"io"
	"slices"
	"time"
)

//go:embed report.html
var reportHTML string

// html/template escapes every name that comes from specs, markers and reports.
var reportTemplate = template.Must(template.New("report").Funcs(template.FuncMap{
	"when":     func(t time.Time) string { return t.Local().Format("2006-01-02 15:04") },
	"newest":   func(runs []Run) []Run { runs = slices.Clone(runs); slices.Reverse(runs); return runs },
	"plural":   plural,
	"failed":   func(t map[string]int) int { return t["failed"] + t["broken"] },
	"skipped":  func(t map[string]int) int { return t["skipped"] + t["unknown"] },
	"total":    func(c Counts) int { return c.Passing + c.Failing + c.Unverified },
	"headline": headline,
}).Parse(reportHTML))

// WriteHTML writes the summary as one page that needs no network and no script.
func WriteHTML(w io.Writer, repo string, now time.Time, res Result, h History) error {
	return reportTemplate.Execute(w, struct {
		Repo string
		Now  time.Time
		Result
		History History
	}{repo, now, res, h})
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// headline states the outcome in one sentence: in requirements where they have
// evidence of their own, otherwise in specs.
func headline(r Result) string {
	if len(r.Specs) == 0 {
		return "No specs found, so there is nothing to prove"
	}
	c, word := r.RequirementCount, "requirement"
	if c.Failing == 0 && (r.SpecCounts.Failing > 0 || c.Passing == 0) {
		c, word = r.SpecCounts, "spec"
	}
	total := c.Passing + c.Failing + c.Unverified
	switch {
	case c.Failing == 1:
		return "1 " + word + " is failing"
	case c.Failing > 1:
		return plural(c.Failing, word) + " are failing"
	case c.Passing == total && total == 1:
		return "The only " + word + " is proven by passing tests"
	case c.Passing == total:
		return "All " + plural(total, word) + " are proven by passing tests"
	}
	return fmt.Sprintf("%d of %s proven by passing tests", c.Passing, plural(total, word))
}
