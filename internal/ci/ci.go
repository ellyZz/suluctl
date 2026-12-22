// Package ci finds out which CI run, branch and commit the command runs for.
package ci

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/ellyZz/suluctl/internal/api"
)

// maxKeyLength is the longest run key the server accepts.
const maxKeyLength = 255

// Context is what a launch is told about the CI run it comes from.
type Context struct {
	RunKey  string // without the suite, see Key
	Suite   string
	Variant string
	Source  api.Source
}

// Key returns the run key that jobs and re-runs of one CI run share, one per
// suite. Empty outside CI: then every upload gets its own launch.
func (c Context) Key() string {
	if c.RunKey == "" {
		return ""
	}
	key := c.RunKey
	if c.Suite != "" {
		key += ":" + c.Suite
	}
	if len(key) > maxKeyLength {
		key = fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(key)))
	}
	return key
}

// Detect recognizes GitHub Actions and GitLab CI by their documented variables.
// It reads a fixed list of them; anywhere else the result is empty.
func Detect(getenv func(string) string) Context {
	switch {
	case getenv("GITHUB_ACTIONS") == "true":
		return github(getenv)
	case getenv("GITLAB_CI") == "true":
		return gitlab(getenv)
	}
	return Context{}
}

// githubEvent is the part of the webhook payload that no variable carries.
type githubEvent struct {
	PullRequest *struct {
		Number  int    `json:"number"`
		Title   string `json:"title"`
		HTMLURL string `json:"html_url"`
		Head    struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
	} `json:"pull_request"`
	Repository struct {
		DefaultBranch string `json:"default_branch"`
	} `json:"repository"`
	HeadCommit struct {
		Message string `json:"message"`
	} `json:"head_commit"`
}

func github(getenv func(string) string) Context {
	var event githubEvent
	// Without a readable event the launch only knows less about its origin.
	if raw, err := os.ReadFile(getenv("GITHUB_EVENT_PATH")); err == nil {
		_ = json.Unmarshal(raw, &event)
	}
	repo, runID := getenv("GITHUB_REPOSITORY"), getenv("GITHUB_RUN_ID")
	repoURL := getenv("GITHUB_SERVER_URL") + "/" + repo
	src := api.Source{
		Provider:      "github",
		Repository:    repo,
		DefaultBranch: event.Repository.DefaultBranch,
		Actor:         firstOf(getenv("GITHUB_TRIGGERING_ACTOR"), getenv("GITHUB_ACTOR")),
		Workflow:      getenv("GITHUB_WORKFLOW"),
		RunAttempt:    positive(getenv("GITHUB_RUN_ATTEMPT")),
	}
	var key string
	if repo != "" && runID != "" {
		key = "github:" + repo + ":" + runID
		src.RunURL = repoURL + "/actions/runs/" + runID
	}

	refNumber, isPullRef := strings.CutPrefix(getenv("GITHUB_REF"), "refs/pull/")
	switch {
	case event.PullRequest != nil:
		pr := event.PullRequest
		src.Branch, src.TargetBranch = pr.Head.Ref, pr.Base.Ref
		src.CommitSHA, src.Title = pr.Head.SHA, pr.Title
		src.PRNumber, src.PRURL = pr.Number, pr.HTMLURL
	case getenv("GITHUB_HEAD_REF") != "" || isPullRef:
		// No commit: GITHUB_SHA is a temporary merge commit here, and only the event has the real one.
		src.Branch, src.TargetBranch = getenv("GITHUB_HEAD_REF"), getenv("GITHUB_BASE_REF")
		number, _, _ := strings.Cut(refNumber, "/")
		if src.PRNumber = positive(number); isPullRef && src.PRNumber > 0 {
			src.PRURL = repoURL + "/pull/" + number
		}
	default:
		if getenv("GITHUB_REF_TYPE") == "branch" {
			src.Branch = getenv("GITHUB_REF_NAME")
		}
		src.CommitSHA = getenv("GITHUB_SHA")
		src.Title, _, _ = strings.Cut(event.HeadCommit.Message, "\n")
	}
	return Context{RunKey: key, Source: src}
}

func gitlab(getenv func(string) string) Context {
	project, pipeline := getenv("CI_PROJECT_PATH"), getenv("CI_PIPELINE_ID")
	src := api.Source{
		Provider:      "gitlab",
		Repository:    project,
		Branch:        firstOf(getenv("CI_MERGE_REQUEST_SOURCE_BRANCH_NAME"), getenv("CI_COMMIT_BRANCH")),
		TargetBranch:  getenv("CI_MERGE_REQUEST_TARGET_BRANCH_NAME"),
		DefaultBranch: getenv("CI_DEFAULT_BRANCH"),
		// The first one is set only in merged results pipelines, which build a temporary commit.
		CommitSHA: firstOf(getenv("CI_MERGE_REQUEST_SOURCE_BRANCH_SHA"), getenv("CI_COMMIT_SHA")),
		Title:     firstOf(getenv("CI_MERGE_REQUEST_TITLE"), getenv("CI_COMMIT_TITLE")),
		Actor:     getenv("GITLAB_USER_LOGIN"),
		PRNumber:  positive(getenv("CI_MERGE_REQUEST_IID")),
		Workflow:  getenv("CI_PIPELINE_NAME"),
		RunURL:    getenv("CI_PIPELINE_URL"),
	}
	if url := getenv("CI_MERGE_REQUEST_PROJECT_URL"); url != "" && src.PRNumber > 0 {
		src.PRURL = url + "/-/merge_requests/" + strconv.Itoa(src.PRNumber)
	}
	// GitLab counts retries per job and starts at 0; before 19.3 it does not tell.
	if retries, err := strconv.Atoi(getenv("CI_JOB_RETRY_COUNT")); err == nil && retries >= 0 {
		src.RunAttempt = retries + 1
	}
	var key string
	if project != "" && pipeline != "" {
		key = "gitlab:" + project + ":" + pipeline
	}
	return Context{RunKey: key, Source: src}
}

func firstOf(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// positive returns 0, which is not sent, for anything but a positive number.
func positive(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0
	}
	return n
}
