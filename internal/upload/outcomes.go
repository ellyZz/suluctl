package upload

import (
	"os"
	"path"
	"slices"
	"sort"

	"github.com/ellyZz/suluctl/internal/api"
	"github.com/ellyZz/suluctl/internal/scan"
)

// Outcomes keeps the last outcome of every file this command sent. The server's
// list covers the whole launch, so it also has the files of parallel jobs.
type Outcomes struct {
	rows map[string][]api.FileResult // by file name; a ZIP has a row per entry
}

// Add records the server's answer for a batch and returns the files worth
// sending again. The server answers with the bare file name, in request order.
func (o *Outcomes) Add(batch []scan.FileState, answer []api.FileResult) (again []scan.FileState) {
	perFile := make([][]api.FileResult, len(batch))
	var unmatched []api.FileResult
	for _, r := range answer {
		i := -1
		for j, f := range batch {
			// A file that is alone in its request owns every row, see Batches.
			if len(batch) == 1 || perFile[j] == nil && path.Base(f.Name) == path.Base(r.FileName) {
				i = j
				break
			}
		}
		if i < 0 {
			unmatched = append(unmatched, r)
			continue
		}
		if path.Base(r.FileName) == path.Base(batch[i].Name) {
			r.FileName = batch[i].Name
		} else {
			r.FileName = batch[i].Name + "!" + r.FileName
		}
		perFile[i] = append(perFile[i], r)
	}
	for _, r := range unmatched {
		o.set(r.FileName, []api.FileResult{r})
	}
	for i, f := range batch {
		rows := perFile[i]
		if rows == nil {
			// Not sent: gone since the scan, which is normal while tests run, or unreadable.
			if _, err := os.Stat(f.Path); err == nil && len(unmatched) == 0 {
				o.Reject(f, "not sent: the file could not be read")
			}
			continue
		}
		o.set(f.Name, rows)
		if slices.ContainsFunc(rows, api.FileResult.Resend) {
			again = append(again, f)
		}
	}
	return again
}

// Reject records a file that never reached the launch.
func (o *Outcomes) Reject(f scan.FileState, reason string) {
	o.set(f.Name, []api.FileResult{{FileName: f.Name, Status: "FAILED", Error: reason}})
}

func (o *Outcomes) set(name string, rows []api.FileResult) {
	if o.rows == nil {
		o.rows = map[string][]api.FileResult{}
	}
	onlyDuplicates := !slices.ContainsFunc(rows, func(r api.FileResult) bool { return r.Status != "DUPLICATE" })
	failedBefore := slices.ContainsFunc(o.rows[name], func(r api.FileResult) bool { return r.Status == "FAILED" })
	if o.rows[name] != nil && onlyDuplicates && !failedBefore {
		return // sent twice by us: the first answer says more
	}
	o.rows[name] = rows
}

// Rows returns the outcomes ordered by file name.
func (o *Outcomes) Rows() []api.FileResult {
	names := make([]string, 0, len(o.rows))
	for name := range o.rows {
		names = append(names, name)
	}
	sort.Strings(names)
	var out []api.FileResult
	for _, name := range names {
		out = append(out, o.rows[name]...)
	}
	return out
}

// HasReport reports whether at least one test report is in the launch.
func HasReport(rows []api.FileResult) bool {
	return slices.ContainsFunc(rows, func(r api.FileResult) bool {
		if r.Status != "PARSED" && r.Status != "DUPLICATE" {
			return false
		}
		switch r.Kind {
		case "ALLURE_CONTAINER", "ALLURE_ATTACHMENT", "AUX", "UNKNOWN":
			return false
		}
		return true
	})
}

// Settle replaces a pending attachment's status by the one it has in the
// server's list, which knows whether a result has referred to it since.
func Settle(rows, ledger []api.FileResult) []api.FileResult {
	status := map[string]string{}
	for _, r := range ledger {
		if r.Kind == "ALLURE_ATTACHMENT" {
			status[path.Base(r.FileName)] = r.Status
		}
	}
	out := slices.Clone(rows)
	for i, r := range out {
		if s := status[path.Base(r.FileName)]; r.Status == "PENDING_LINK" && s != "" {
			out[i].Status = s
		}
	}
	return out
}

// Missing returns the failures that an older server did not put on its list.
func Missing(rows, ledger []api.FileResult) []api.FileResult {
	listed := map[string]bool{}
	for _, r := range ledger {
		listed[path.Base(r.FileName)] = true
	}
	var out []api.FileResult
	for _, r := range rows {
		if r.Status == "FAILED" && !listed[path.Base(r.FileName)] {
			out = append(out, r)
		}
	}
	return out
}
