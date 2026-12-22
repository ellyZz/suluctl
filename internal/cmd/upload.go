package cmd

import (
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/ellyZz/suluctl/internal/config"
	"github.com/ellyZz/suluctl/internal/scan"
	"github.com/ellyZz/suluctl/internal/upload"
)

// Upload implements `suluctl upload`. Returns the process exit code:
// 0 = everything is in the launch, 1 = a file failed, no report was found or the
// upload broke off, 2 = usage error.
func Upload(args []string, out, errW io.Writer, version string) int {
	cfg := config.FromEnv()
	var results string
	var tags stringList
	envVars := kvMap{}

	fs := flag.NewFlagSet("upload", flag.ContinueOnError)
	fs.SetOutput(errW)
	fs.StringVar(&results, "results", "", "results directory, file, or glob (required)")
	fs.StringVar(&cfg.URL, "url", cfg.URL, "Sulu base URL (env SULU_URL)")
	tokenFlag(fs, &cfg.Token, "API token (env SULU_TOKEN)")
	fs.Int64Var(&cfg.ProjectID, "project", cfg.ProjectID, "project id (env SULU_PROJECT_ID)")
	fs.StringVar(&cfg.LaunchName, "launch-name", cfg.LaunchName, "launch name (env SULU_LAUNCH_NAME)")
	fs.StringVar(&cfg.LaunchUUID, "launch-uuid", cfg.LaunchUUID, "upload into an existing launch by clientUuid (env SULU_LAUNCH_UUID; set by Sulu Jobs)")
	fs.StringVar(&cfg.Environment, "env", "", "launch environment")
	fs.Var(&tags, "tag", "launch tag (repeatable)")
	fs.Var(&envVars, "env-var", "launch env var K=V (repeatable)")
	fs.BoolVar(&cfg.Insecure, "insecure", false, "skip TLS certificate verification")
	ctx := ciFlags(fs, errW)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	cfg.Tags, cfg.EnvVars = tags, envVars
	if results == "" {
		fmt.Fprintln(errW, "--results is required")
		return 2
	}
	if err := cfg.Validate(); err != nil {
		fmt.Fprintln(errW, err)
		return 2
	}
	if cfg.Insecure {
		fmt.Fprintln(errW, "WARNING: --insecure skips TLS certificate verification (MITM risk); prefer adding your CA to the system trust store")
	}

	files, err := scan.Collect(results)
	if err != nil {
		fmt.Fprintln(errW, err)
		return 1
	}

	client := newClient(cfg, version)
	client.Logf = func(format string, a ...any) { fmt.Fprintf(errW, format+"\n", a...) }

	session, err := client.CreateLaunch(launchRequest(cfg, ctx))
	if err != nil {
		fmt.Fprintf(errW, "creating launch failed: %v\n", err)
		return 1
	}
	fmt.Fprintf(out, "launch %d: uploading %d files\n", session.LaunchID, len(files))

	var outcomes upload.Outcomes
	totalFailure := false
	notSent := len(files)
	for _, batch := range upload.Batches(files) {
		if _, err := send(client, session, batch, &outcomes); err != nil {
			if len(batch) == 1 && isolatableFileError(err, batch[0].Size) {
				// per-file isolation: a request-level rejection of a single
				// (oversize) file fails that file only, not the run (spec §6)
				fmt.Fprintf(errW, "file %s rejected: %v\n", batch[0].Path, err)
				outcomes.Reject(batch[0], err.Error())
				notSent--
				continue
			}
			// auth/402/409 or exhausted retries — total failure (spec §4);
			// 409 additionally means the session is closed, so stop uploading
			fmt.Fprintf(errW, "upload failed: %v\n%d files were not sent\n", err, notSent)
			totalFailure = true
			break
		}
		notSent -= len(batch)
	}

	complete := finishAndReport(client, session, &outcomes, "", out, errW, cfg.URL)
	if totalFailure || !complete {
		return 1
	}
	return 0
}
