package main

import (
	"fmt"
	"os"

	"github.com/ellyZz/suluctl/internal/cmd"
)

// Set via goreleaser ldflags.
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

const usage = `suluctl — which requirements are proven by passing tests, and test reports into Sulu TMS

Usage:
  suluctl init     [--framework X] [--package P] [--dry-run] [--force]
  suluctl sync-ids [--framework X] [--package P] [--dir D] [--dry-run] [--force]
  suluctl upload   --results <dir|file|glob> [flags]
  suluctl watch    --results <dir> [flags] -- <test command...>
  suluctl up       [--port N] [--data D] [--frontend D] [--new-link]
  suluctl sync     [--dir D] [--project N] [--url U] [--json] [--gate] [--strict]
  suluctl verify   [--dir D] [--specs D] [--results P] [--json] [--html F] [--gate] [--strict]
  suluctl hook stop    (for coding agents: called by the plugin, not by hand)
  suluctl version

Config (flags override env): SULU_URL, SULU_TOKEN, SULU_PROJECT_ID, SULU_LAUNCH_NAME.
In GitHub Actions and GitLab CI, jobs of one run share a launch; elsewhere set SULU_RUN_KEY.
Run 'suluctl upload -h' or 'suluctl watch -h' for flags.
`

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
	switch args[0] {
	case "upload":
		return cmd.Upload(args[1:], os.Stdout, os.Stderr, version)
	case "watch":
		return cmd.Watch(args[1:], os.Stdout, os.Stderr, version)
	case "up":
		return cmd.Up(args[1:], os.Stdout, os.Stderr)
	case "sync":
		return cmd.Sync(args[1:], os.Stdout, os.Stderr, version)
	case "verify":
		return cmd.Verify(args[1:], os.Stdout, os.Stderr)
	case "hook":
		return cmd.Hook(args[1:], os.Stdin, os.Stdout, os.Stderr)
	case "init":
		return cmd.Init(args[1:], os.Stdout, os.Stderr, version)
	case "sync-ids":
		return cmd.SyncIDs(args[1:], os.Stdout, os.Stderr, version)
	case "version", "--version", "-v":
		fmt.Printf("suluctl %s (commit %s, built %s)\n", version, commit, date)
		return 0
	case "help", "-h", "--help":
		fmt.Print(usage)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", args[0], usage)
		return 2
	}
}
