package cmd

import (
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/ellyZz/suluctl/internal/api"
	"github.com/ellyZz/suluctl/internal/config"
	"github.com/ellyZz/suluctl/internal/scan"
	"github.com/ellyZz/suluctl/internal/upload"
)

// newClient is a seam for tests (lets them disable retry backoff sleeps).
var newClient = func(cfg config.Config, version string) *api.Client {
	return api.New(cfg.URL, cfg.Token, cfg.Insecure, version)
}

// isolatableFileError reports whether a request-level error on a SINGLE-file
// batch should fail just that file rather than the run (spec §6 step 3).
// Auth/billing/conflict (401/402/403/404/409) are run-level conditions and are
// never isolated. Retryable-class errors (5xx/429) that survived retries mean a
// server outage — total failure — EXCEPT for a file above the server's per-file
// cap, where the 5xx IS the oversize rejection (Spring's servlet-level
// max-file-size rejects the request before the controller and surfaces as 500).
// Other 4xx (413-class) are file-level rejections. Network errors are never
// isolated (watch keeps retrying them on later ticks).
func isolatableFileError(err error, fileSize int64) bool {
	var apiErr *api.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	switch apiErr.Status {
	case 401, 402, 403, 404, 409:
		return false
	}
	if apiErr.Retryable() {
		return fileSize > upload.SoloFileBytes
	}
	return apiErr.Status >= 400 && apiErr.Status < 500
}

// maxResends is how often a file is sent again when the server failed to store it.
const maxResends = 3

// send uploads one batch and records its outcomes. It returns the files that
// the server still could not store after sending them again.
func send(client *api.Client, session api.LaunchSession, batch []scan.FileState, outcomes *upload.Outcomes) ([]scan.FileState, error) {
	for attempt := 0; ; attempt++ {
		answer, err := client.UploadFiles(session, toFiles(batch))
		if err != nil {
			return nil, err
		}
		batch = outcomes.Add(batch, answer)
		if len(batch) == 0 || attempt == maxResends {
			return batch, nil
		}
		client.Sleep(time.Second << attempt)
	}
}

// finishAndReport finishes the session and prints the summary with the launch
// link. It returns false when the launch lacks something that was to be
// uploaded; `watch` ignores that and always exits with the child's code.
func finishAndReport(client *api.Client, session api.LaunchSession, outcomes *upload.Outcomes,
	executionState string, out, errW io.Writer, baseURL string) bool {

	complete := true
	if err := client.Finish(session, executionState); err != nil {
		fmt.Fprintf(errW, "finish failed: %v\n", err)
		complete = false
	}
	own := outcomes.Rows()
	ledger, err := client.Ledger(session.LaunchUUID)
	if err != nil {
		fmt.Fprintf(errW, "ledger fetch failed (%v) — summary from upload responses only\n", err)
	}
	var summary upload.Summary
	if err != nil || session.SessionID != "" {
		// The ledger also lists the files of parallel jobs, which are not ours to report.
		own = upload.Settle(own, ledger)
		summary = upload.Summarize(own, own, nil)
	} else {
		summary = upload.Summarize(ledger, own, upload.Missing(own, ledger))
	}
	summary.Print(out)
	if summary.Failed > 0 {
		fmt.Fprintf(errW, "%d files are not in the launch\n", summary.Failed)
		complete = false
	}
	if !upload.HasReport(own) {
		fmt.Fprintln(errW, "no test report was imported (allure-results or JUnit XML); check --results")
		complete = false
	}
	fmt.Fprintf(out, "\nLaunch: %s/app/launches/%d\n", baseURL, session.LaunchID)
	return complete
}

func toFiles(batch []scan.FileState) []api.File {
	out := make([]api.File, len(batch))
	for i, f := range batch {
		out[i] = api.File{Path: f.Path, Name: f.Name}
	}
	return out
}

func paths(batch []scan.FileState) []string {
	out := make([]string, len(batch))
	for i, f := range batch {
		out[i] = f.Path
	}
	return out
}
