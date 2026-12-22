package cmd

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/ellyZz/suluctl/internal/api"
	"github.com/ellyZz/suluctl/internal/ci"
	"github.com/ellyZz/suluctl/internal/config"
)

// tokenFlag registers --token without its value as the default: -h and usage
// errors print the defaults, and a CI log is no place for a token.
func tokenFlag(fs *flag.FlagSet, token *string, usage string) {
	fs.StringVar(token, "token", *token, usage)
	fs.Lookup("token").DefValue = ""
}

// ciFlags registers the flags that tell which CI run a launch belongs to. The
// detected values are the defaults, SULU_* variables override them, flags both.
func ciFlags(fs *flag.FlagSet, errW io.Writer) *ci.Context {
	ctx := ci.Detect(os.Getenv)
	src := &ctx.Source
	for _, f := range []struct {
		name, env, usage string
		str              *string
		num              *int
	}{
		{"run-key", "SULU_RUN_KEY", "key of the CI run; uploads with the same key share one launch", &ctx.RunKey, nil},
		{"suite", "SULU_SUITE", "suite name; every suite of a CI run gets its own launch", &ctx.Suite, nil},
		{"variant", "SULU_VARIANT", "what sets this job's tests apart from the same tests in another job, e.g. a browser", &ctx.Variant, nil},
		{"ci-provider", "SULU_CI_PROVIDER", "CI system", &src.Provider, nil},
		{"repository", "SULU_REPOSITORY", "repository, e.g. acme/shop", &src.Repository, nil},
		{"branch", "SULU_BRANCH", "branch", &src.Branch, nil},
		{"target-branch", "SULU_TARGET_BRANCH", "target branch of the pull request", &src.TargetBranch, nil},
		{"default-branch", "SULU_DEFAULT_BRANCH", "default branch of the repository", &src.DefaultBranch, nil},
		{"commit", "SULU_COMMIT", "commit SHA", &src.CommitSHA, nil},
		{"title", "SULU_TITLE", "title of the pull request or commit", &src.Title, nil},
		{"actor", "SULU_ACTOR", "who started the CI run", &src.Actor, nil},
		{"pr-number", "SULU_PR_NUMBER", "pull request number", nil, &src.PRNumber},
		{"pr-url", "SULU_PR_URL", "pull request link", &src.PRURL, nil},
		{"workflow", "SULU_WORKFLOW", "workflow or pipeline name", &src.Workflow, nil},
		{"run-url", "SULU_RUN_URL", "link to the CI run", &src.RunURL, nil},
		{"run-attempt", "SULU_RUN_ATTEMPT", "attempt of the CI run, from 1", nil, &src.RunAttempt},
	} {
		usage := f.usage + " (env " + f.env + ")"
		if f.str != nil {
			fs.StringVar(f.str, f.name, *f.str, usage)
		} else {
			fs.IntVar(f.num, f.name, *f.num, usage)
		}
		if v := os.Getenv(f.env); v != "" {
			old := fs.Lookup(f.name).Value.String()
			if err := fs.Set(f.name, v); err != nil {
				// Some CI systems put "false" here when there is no pull request.
				fmt.Fprintf(errW, "WARNING: %s=%q is not a number, ignored\n", f.env, v)
				_ = fs.Set(f.name, old)
			}
		}
	}
	return &ctx
}

// launchRequest is what upload and watch start a session with.
func launchRequest(cfg config.Config, ctx *ci.Context) api.LaunchRequest {
	req := api.LaunchRequest{
		ProjectID:   cfg.ProjectID,
		ClientUUID:  cfg.LaunchUUID,
		Name:        cfg.LaunchName,
		Environment: cfg.Environment,
		Tags:        cfg.Tags,
		EnvVars:     cfg.EnvVars,
		RunKey:      ctx.Key(),
		Suite:       ctx.Suite,
		Variant:     ctx.Variant,
	}
	if ctx.Source != (api.Source{}) {
		req.Source = &ctx.Source
	}
	return req
}

// stringList is a repeatable string flag (--tag a --tag b).
type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error {
	*s = append(*s, v)
	return nil
}

// kvMap is a repeatable K=V flag (--env-var BRANCH=main).
type kvMap map[string]string

func (m *kvMap) String() string { return fmt.Sprintf("%v", map[string]string(*m)) }
func (m *kvMap) Set(v string) error {
	k, val, ok := strings.Cut(v, "=")
	if !ok || k == "" {
		return fmt.Errorf("expected K=V, got %q", v)
	}
	if *m == nil {
		*m = kvMap{}
	}
	(*m)[k] = val
	return nil
}
