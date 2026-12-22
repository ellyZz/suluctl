package ci

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ellyZz/suluctl/internal/api"
)

func with(base map[string]string, changes ...string) map[string]string {
	out := map[string]string{}
	for k, v := range base {
		out[k] = v
	}
	for i := 0; i < len(changes); i += 2 {
		out[changes[i]] = changes[i+1]
	}
	return out
}

func TestDetect(t *testing.T) {
	event := func(name, content string) string {
		p := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	push := map[string]string{
		"GITHUB_ACTIONS": "true", "GITHUB_REPOSITORY": "acme/shop", "GITHUB_RUN_ID": "123456",
		"GITHUB_RUN_ATTEMPT": "1", "GITHUB_WORKFLOW": "Backend", "GITHUB_SERVER_URL": "https://github.com",
		"GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/main", "GITHUB_REF_NAME": "main",
		"GITHUB_REF_TYPE": "branch", "GITHUB_SHA": "aaa", "GITHUB_ACTOR": "ann", "GITHUB_TRIGGERING_ACTOR": "ann",
		"GITHUB_EVENT_PATH": event("push.json",
			`{"head_commit":{"message":"Fix cart\n\nlong text"},"repository":{"default_branch":"main"}}`),
	}
	pull := with(push, "GITHUB_EVENT_NAME", "pull_request", "GITHUB_REF", "refs/pull/42/merge",
		"GITHUB_REF_NAME", "42/merge", "GITHUB_SHA", "merge-commit",
		"GITHUB_HEAD_REF", "feature/cart", "GITHUB_BASE_REF", "main",
		"GITHUB_EVENT_PATH", event("pull.json", `{"number":42,"pull_request":{"number":42,"title":"Cart",
			"html_url":"https://github.com/acme/shop/pull/42",
			"head":{"ref":"feature/cart","sha":"pushed-commit"},"base":{"ref":"main"}},
			"repository":{"default_branch":"main"}}`))
	pushed := api.Source{Provider: "github", Repository: "acme/shop", Branch: "main", DefaultBranch: "main",
		CommitSHA: "aaa", Title: "Fix cart", Actor: "ann", Workflow: "Backend",
		RunURL: "https://github.com/acme/shop/actions/runs/123456", RunAttempt: 1}
	pulled := pushed
	pulled.Branch, pulled.TargetBranch, pulled.CommitSHA, pulled.Title = "feature/cart", "main", "pushed-commit", "Cart"
	pulled.PRNumber, pulled.PRURL = 42, "https://github.com/acme/shop/pull/42"

	rerun, tag, noEvent, pullNoEvent := pushed, pushed, pushed, pulled
	rerun.RunAttempt, rerun.Actor = 2, "bob"
	tag.Branch = ""
	noEvent.Title, noEvent.DefaultBranch = "", ""
	pullNoEvent.CommitSHA, pullNoEvent.Title, pullNoEvent.DefaultBranch = "", "", ""

	branch := map[string]string{
		"GITLAB_CI": "true", "CI_PROJECT_PATH": "acme/web/shop", "CI_PIPELINE_ID": "77",
		"CI_PIPELINE_URL": "https://gitlab.example.com/acme/web/shop/-/pipelines/77", "CI_PIPELINE_NAME": "Tests",
		"CI_COMMIT_SHA": "bbb", "CI_COMMIT_BRANCH": "main", "CI_COMMIT_TITLE": "Fix cart",
		"CI_DEFAULT_BRANCH": "main", "GITLAB_USER_LOGIN": "ann", "CI_JOB_RETRY_COUNT": "0",
	}
	merge := with(branch, "CI_COMMIT_BRANCH", "", "CI_MERGE_REQUEST_IID", "5",
		"CI_MERGE_REQUEST_PROJECT_URL", "https://gitlab.example.com/acme/web/shop",
		"CI_MERGE_REQUEST_TITLE", "Cart", "CI_MERGE_REQUEST_SOURCE_BRANCH_NAME", "feature/cart",
		"CI_MERGE_REQUEST_TARGET_BRANCH_NAME", "main")
	branched := api.Source{Provider: "gitlab", Repository: "acme/web/shop", Branch: "main", DefaultBranch: "main",
		CommitSHA: "bbb", Title: "Fix cart", Actor: "ann", Workflow: "Tests",
		RunURL: "https://gitlab.example.com/acme/web/shop/-/pipelines/77", RunAttempt: 1}
	merged := branched
	merged.Branch, merged.TargetBranch, merged.Title = "feature/cart", "main", "Cart"
	merged.PRNumber, merged.PRURL = 5, "https://gitlab.example.com/acme/web/shop/-/merge_requests/5"
	mergedResults, retried, olderGitlab := merged, branched, branched
	mergedResults.CommitSHA = "pushed-commit"
	retried.RunAttempt = 2
	olderGitlab.RunAttempt = 0

	const githubKey, gitlabKey = "github:acme/shop:123456", "gitlab:acme/web/shop:77"
	for _, c := range []struct {
		name string
		env  map[string]string
		key  string
		want api.Source
	}{
		{"github push", push, githubKey, pushed},
		{"github pull request", pull, githubKey, pulled},
		{"github re-run", with(push, "GITHUB_RUN_ATTEMPT", "2", "GITHUB_TRIGGERING_ACTOR", "bob"), githubKey, rerun},
		{"github tag", with(push, "GITHUB_REF_TYPE", "tag", "GITHUB_REF_NAME", "v1"), githubKey, tag},
		{"github push, no event file", with(push, "GITHUB_EVENT_PATH", "/nonexistent"), githubKey, noEvent},
		{"github pull request, no event file", with(pull, "GITHUB_EVENT_PATH", ""), githubKey, pullNoEvent},
		{"github pull request, damaged event file",
			with(pull, "GITHUB_EVENT_PATH", event("bad.json", `{"number":`)), githubKey, pullNoEvent},
		{"gitlab branch", branch, gitlabKey, branched},
		{"gitlab merge request", merge, gitlabKey, merged},
		{"gitlab merged results", with(merge, "CI_MERGE_REQUEST_SOURCE_BRANCH_SHA", "pushed-commit"), gitlabKey, mergedResults},
		{"gitlab retried job", with(branch, "CI_JOB_RETRY_COUNT", "1"), gitlabKey, retried},
		{"gitlab before 19.3", with(branch, "CI_JOB_RETRY_COUNT", ""), gitlabKey, olderGitlab},
		{"no CI", map[string]string{"SULU_TOKEN": "secret", "CI": "true"}, "", api.Source{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := Detect(func(k string) string { return c.env[k] })
			if got.Key() != c.key {
				t.Errorf("key: want %q, got %q", c.key, got.Key())
			}
			if got.Source != c.want {
				t.Errorf("source:\nwant %+v\ngot  %+v", c.want, got.Source)
			}
		})
	}
}

func TestKey(t *testing.T) {
	if got := (Context{RunKey: "k", Suite: "api"}).Key(); got != "k:api" {
		t.Errorf("got %q", got)
	}
	if got := (Context{Suite: "api"}).Key(); got != "" {
		t.Errorf("a suite alone must not join launches, got %q", got)
	}
	long := strings.Repeat("x", 300)
	a, b := Context{RunKey: long, Suite: "a"}.Key(), Context{RunKey: long, Suite: "b"}.Key()
	if len(a) > maxKeyLength || a == b {
		t.Errorf("long keys must fit and stay distinct: %q %q", a, b)
	}
}
