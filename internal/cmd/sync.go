package cmd

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/ellyZz/suluctl/internal/api"
	"github.com/ellyZz/suluctl/internal/config"
	"github.com/ellyZz/suluctl/internal/upload"
	"github.com/ellyZz/suluctl/internal/verify"
)

const (
	localURL = "http://127.0.0.1:8484"
	// The real server accepts at most this many documents in one sync.
	maxSyncDocuments = 100
)

// Sync implements `suluctl sync`: send the repository's specs, marker links
// and test reports to a Sulu instance, then print what that instance now says
// is verified. Exit code: 0 = synced, 1 = gate failed, 2 = usage error or
// nothing to sync, 3 = the instance is unreachable or refuses the credential.
func Sync(args []string, out, errW io.Writer, version string) int {
	cfg := config.FromEnv()
	var dir, specsDir, dataDir string
	var results stringList
	var asJSON, gate, strict bool

	home, _ := os.UserHomeDir()
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	fs.SetOutput(errW)
	fs.StringVar(&dir, "dir", ".", "repository root")
	fs.StringVar(&specsDir, "specs", "", "spec directory (default <dir>/openspec/specs)")
	fs.Var(&results, "results", "test report directory, file, or glob (repeatable; default: conventional locations under <dir>)")
	fs.StringVar(&cfg.URL, "url", cfg.URL, "Sulu base URL (env SULU_URL; default the local instance, "+localURL+")")
	fs.StringVar(&cfg.Token, "token", cfg.Token, "API token (env SULU_TOKEN; default the local instance's, from <data>/token)")
	fs.StringVar(&dataDir, "data", filepath.Join(home, ".sulu"), "data directory of the local instance")
	fs.Int64Var(&cfg.ProjectID, "project", cfg.ProjectID, "project id (env SULU_PROJECT_ID; default: the project named after the repository directory, created if absent)")
	fs.StringVar(&cfg.LaunchName, "launch-name", cfg.LaunchName, "launch name (env SULU_LAUNCH_NAME)")
	fs.BoolVar(&asJSON, "json", false, "print the summary as JSON")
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
	if len(repo.specs) > maxSyncDocuments {
		// shortcut: one request only; upgrade to batches when a repository has more specs than this.
		fmt.Fprintf(errW, "%d spec documents found; sync sends at most %d\n", len(repo.specs), maxSyncDocuments)
		return 2
	}

	if cfg.URL == "" {
		cfg.URL = localURL
	}
	cfg.URL = strings.TrimRight(cfg.URL, "/")
	if cfg.Token == "" {
		raw, err := os.ReadFile(filepath.Join(dataDir, "token"))
		if err != nil {
			fmt.Fprintf(errW, "no API token: set --token or SULU_TOKEN, or start the local instance with `suluctl up` (its token is read from %s)\n", filepath.Join(dataDir, "token"))
			return 3
		}
		cfg.Token = strings.TrimSpace(string(raw))
	}
	// Fail at once when nothing is listening, instead of after the client's retries.
	if u, err := url.Parse(cfg.URL); err == nil {
		host := u.Host
		if u.Port() == "" {
			port := "80"
			if u.Scheme == "https" {
				port = "443"
			}
			host = net.JoinHostPort(u.Hostname(), port)
		}
		conn, err := net.DialTimeout("tcp", host, 2*time.Second)
		if err != nil {
			fmt.Fprintf(errW, "cannot reach Sulu at %s: %v\nStart the local instance with `suluctl up`, or point --url at another one.\n", cfg.URL, err)
			return 3
		}
		conn.Close()
	}

	client := newClient(cfg, version)
	client.Logf = func(format string, a ...any) { fmt.Fprintf(errW, format+"\n", a...) }
	report := func(what string, err error) int {
		var apiErr *api.APIError
		if errors.As(err, &apiErr) && (apiErr.Status == http.StatusUnauthorized || apiErr.Status == http.StatusForbidden) {
			fmt.Fprintf(errW, "%s: Sulu at %s refuses the credential (HTTP %d). Check --token / SULU_TOKEN.\n", what, cfg.URL, apiErr.Status)
			return 3
		}
		fmt.Fprintf(errW, "%s failed: %v\n", what, err)
		return 1
	}

	if cfg.ProjectID == 0 {
		abs, _ := filepath.Abs(dir)
		id, err := resolveProject(client, filepath.Base(abs))
		if err != nil {
			return report("finding the project", err)
		}
		cfg.ProjectID = id
	}
	repo.describe(errW)

	if len(repo.files) > 0 {
		session, err := client.CreateLaunch(api.LaunchRequest{ProjectID: cfg.ProjectID, Name: cfg.LaunchName})
		if err != nil {
			return report("creating the launch", err)
		}
		for _, batch := range upload.Batches(repo.files) {
			if _, err := client.UploadFiles(session.LaunchUUID, paths(batch)); err != nil {
				return report("uploading reports", err)
			}
		}
		if err := client.Finish(session.LaunchUUID, ""); err != nil {
			return report("finishing the launch", err)
		}
		fmt.Fprintf(errW, "launch: %s/app/launches/%d\n", cfg.URL, session.LaunchID)
	}

	local := verify.Compute(repo.specs, repo.markers, repo.tests)
	if len(repo.specs) > 0 {
		if err := sendSpecs(client, cfg.ProjectID, repo); err != nil {
			return report("syncing specifications", err)
		}
	}

	res, err := fetchOverview(client, cfg.ProjectID, local)
	var apiErr *api.APIError
	switch {
	case errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound:
		fmt.Fprintln(errW, "this Sulu instance has no project overview; showing the result computed from the repository")
		res = local
	case err != nil:
		return report("reading the overview", err)
	}

	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res); err != nil {
			fmt.Fprintln(errW, err)
			return 1
		}
	} else {
		res.Print(out)
	}
	if (gate || strict) && res.Failed(strict) {
		return 1
	}
	return 0
}

var notKeyChar = regexp.MustCompile(`[^A-Z0-9]`)

// resolveProject returns the project named after the repository, creating it
// when the instance has none: one project per repository, with no setup.
func resolveProject(client *api.Client, name string) (int64, error) {
	var projects []struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	if err := client.Call(http.MethodGet, "/api/projects", nil, &projects); err != nil {
		return 0, err
	}
	for _, p := range projects {
		if p.Name == name {
			return p.ID, nil
		}
	}
	key := notKeyChar.ReplaceAllString(strings.ToUpper(name), "")
	if len(key) > 6 {
		key = key[:6]
	}
	if key == "" {
		key = "REPO"
	}
	var created struct {
		ID int64 `json:"id"`
	}
	var err error
	for _, suffix := range []string{"", "2", "3", "4", "5"} { // another project may already hold the key
		err = client.Call(http.MethodPost, "/api/projects", map[string]string{"name": name, "key": key + suffix}, &created)
		var apiErr *api.APIError
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict {
			break
		}
	}
	if err != nil {
		return 0, fmt.Errorf("no project named %q and it could not be created (%w); pass --project", name, err)
	}
	return created.ID, nil
}

// sendSpecs mirrors the spec documents and the links the markers establish.
func sendSpecs(client *api.Client, projectID int64, repo repository) error {
	type document struct {
		Path    string `json:"path"`
		Title   string `json:"title"`
		Content string `json:"content"`
	}
	type link struct {
		Path        string   `json:"path"`
		Requirement string   `json:"requirement"`
		TestIDs     []string `json:"testIds"`
	}
	pathOf := map[string]string{}
	docs := []document{}
	for _, s := range repo.specs {
		file := filepath.Join(repo.specsDir, filepath.FromSlash(s.ID), "spec.md")
		// Checked again at the moment of reading: the file is about to leave the machine.
		if info, err := os.Lstat(file); err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file; refusing to send it", file)
		}
		content, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(repo.dir, file)
		if err != nil {
			rel = file
		}
		pathOf[s.ID] = filepath.ToSlash(rel)
		docs = append(docs, document{Path: pathOf[s.ID], Title: s.ID, Content: string(content)})
	}
	found, _ := verify.Links(repo.specs, repo.markers, repo.tests) // marker errors are reported with the summary
	links := []link{}
	for _, l := range found {
		links = append(links, link{Path: pathOf[l.Spec], Requirement: l.Requirement, TestIDs: l.TestIDs})
	}
	return client.Call(http.MethodPut, fmt.Sprintf("/api/projects/%d/specifications/sync", projectID),
		map[string]any{"documents": docs, "links": links}, nil)
}

// fetchOverview reads the instance's verdict and puts it in verify's form, so
// sync and verify print the same summary. What only the repository knows —
// wrong markers, marked files with no reported tests — comes from local, and
// such a file keeps an item from passing: the instance never hears of it.
func fetchOverview(client *api.Client, projectID int64, local verify.Result) (verify.Result, error) {
	var ov struct {
		Specs []struct {
			Title              string
			Status             string
			Tests              int
			FailedTests        []string
			SkippedTests       []string
			RequirementMarkers bool
			Requirements       []struct {
				Name        string
				Status      string
				Tests       int
				FailedTests []string
			}
		}
		LatestLaunch *struct{ PassedTests, FailedTests, BrokenTests, SkippedTests, UnknownTests int }
	}
	if err := client.Call(http.MethodGet, fmt.Sprintf("/api/projects/%d/overview", projectID), nil, &ov); err != nil {
		return verify.Result{}, err
	}
	missing := map[string][]string{}
	for _, s := range local.Specs {
		missing[s.ID] = s.MissingFiles
		for _, q := range s.Requirements {
			missing[s.ID+"\x00"+q.Name] = q.MissingFiles
		}
	}
	res := verify.Result{Tests: local.Tests,
		Markers: local.Markers, MarkerErrors: local.MarkerErrors, UnmatchedFiles: local.UnmatchedFiles}
	if l := ov.LatestLaunch; l != nil {
		res.Tests = map[string]int{"passed": l.PassedTests, "failed": l.FailedTests, "broken": l.BrokenTests,
			"skipped": l.SkippedTests, "unknown": l.UnknownTests}
	}
	for _, s := range ov.Specs {
		sr := verify.SpecResult{ID: s.Title, Status: s.Status, Tests: s.Tests, FailedTests: s.FailedTests,
			SkippedTests: s.SkippedTests, MissingFiles: missing[s.Title], RequirementMarkers: s.RequirementMarkers, Requirements: []verify.Requirement{}}
		sr.Status = verify.WithMissing(s.Status, sr.MissingFiles)
		res.SpecCounts.Add(sr.Status)
		for _, q := range s.Requirements {
			files := missing[s.Title+"\x00"+q.Name]
			r := verify.Requirement{Name: q.Name, Status: verify.WithMissing(q.Status, files), Tests: q.Tests, FailedTests: q.FailedTests, MissingFiles: files}
			res.RequirementCount.Add(r.Status)
			sr.Requirements = append(sr.Requirements, r)
		}
		res.Specs = append(res.Specs, sr)
	}
	return res, nil
}
