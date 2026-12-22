package api

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

type LaunchRequest struct {
	ProjectID int64 `json:"projectId"`
	// ClientUUID, when set, makes the server upload into an existing launch matched
	// by clientUuid (used by Sulu Jobs via SULU_LAUNCH_UUID). omitempty is load-bearing:
	// off-Job runs must omit the key so the server creates a fresh launch as before.
	ClientUUID  string            `json:"clientUuid,omitempty"`
	Name        string            `json:"name,omitempty"`
	Environment string            `json:"environment,omitempty"`
	Tags        []string          `json:"tags,omitempty"`
	EnvVars     map[string]string `json:"envVars,omitempty"`
	// RunKey names the CI run: sessions of a project with the same key share one launch.
	RunKey  string  `json:"runKey,omitempty"`
	Suite   string  `json:"suite,omitempty"`
	Variant string  `json:"variant,omitempty"`
	Source  *Source `json:"source,omitempty"`
}

// Source tells which CI run, branch and commit a launch comes from.
type Source struct {
	Provider      string `json:"provider,omitempty"`
	Repository    string `json:"repository,omitempty"`
	Branch        string `json:"branch,omitempty"`
	TargetBranch  string `json:"targetBranch,omitempty"` // pull requests only
	DefaultBranch string `json:"defaultBranch,omitempty"`
	CommitSHA     string `json:"commitSha,omitempty"`
	Title         string `json:"title,omitempty"`
	Actor         string `json:"actor,omitempty"`
	PRNumber      int    `json:"prNumber,omitempty"`
	PRURL         string `json:"prUrl,omitempty"`
	Workflow      string `json:"workflow,omitempty"`
	RunURL        string `json:"runUrl,omitempty"`
	RunAttempt    int    `json:"runAttempt,omitempty"`
}

type LaunchSession struct {
	LaunchUUID string `json:"launchUuid"`
	LaunchID   int64  `json:"launchId"`
	// SessionID is empty when the server is older than parallel sessions.
	SessionID string `json:"sessionId"`
}

// File is one file to upload; Name is its path relative to the results directory.
type File struct {
	Path string
	Name string
}

// FileResult is one row of the per-file import ledger (mirrors ImportFileResultDto).
type FileResult struct {
	FileName string `json:"fileName"`
	Kind     string `json:"kind"`
	Status   string `json:"status"`
	Error    string `json:"error"`
}

// Resend reports whether the server failed on its own account, so that sending
// the same file again can succeed. Error has the form "CODE: text".
func (r FileResult) Resend() bool {
	code, _, _ := strings.Cut(r.Error, ":")
	return r.Status == "FAILED" && (code == "NOT_STORED" || code == "INTERNAL_ERROR")
}

// APIError is a non-2xx response. Status drives the retry policy; Message carries
// the server's verbatim message (extracted from the {code,message,...} body shape).
type APIError struct {
	Status  int
	Code    string
	Message string
}

func (e *APIError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("HTTP %d %s: %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("HTTP %d: %s", e.Status, e.Message)
}

// Retryable reports whether the request may be retried.
func (e *APIError) Retryable() bool { return e.Status >= 500 || e.Status == http.StatusTooManyRequests }

type Client struct {
	BaseURL   string
	Token     string
	UserAgent string
	JSON      *http.Client                     // create/finish/ledger
	Uploads   *http.Client                     // multipart uploads (long timeout)
	Sleep     func(time.Duration)              // injectable for tests
	Logf      func(format string, args ...any) // retry/skip warnings; nil = silent
}

func New(baseURL, token string, insecure bool, version string) *Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if insecure {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec
	}
	return &Client{
		BaseURL:   strings.TrimRight(baseURL, "/"),
		Token:     token,
		UserAgent: "suluctl/" + version,
		JSON:      &http.Client{Timeout: 30 * time.Second, Transport: transport},
		Uploads:   &http.Client{Timeout: 10 * time.Minute, Transport: transport},
		Sleep:     time.Sleep,
	}
}

var backoff = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}

// withRetry runs fn up to len(backoff)+1 times. Non-retryable APIErrors abort immediately.
func (c *Client) withRetry(desc string, fn func() error) error {
	for attempt := 0; ; attempt++ {
		err := fn()
		if err == nil {
			return nil
		}
		var apiErr *APIError
		if errors.As(err, &apiErr) && !apiErr.Retryable() {
			return err
		}
		if attempt >= len(backoff) {
			return err
		}
		c.logf("%s failed (%v), retrying in %s", desc, err, backoff[attempt])
		c.Sleep(backoff[attempt])
	}
}

func (c *Client) logf(format string, args ...any) {
	if c.Logf != nil {
		c.Logf(format, args...)
	}
}

func (c *Client) newRequest(method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequest(method, c.BaseURL+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("User-Agent", c.UserAgent)
	return req, nil
}

// checkStatus turns a non-2xx response into *APIError (body capped at 8 KB).
func checkStatus(resp *http.Response) error {
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	apiErr := &APIError{Status: resp.StatusCode, Message: strings.TrimSpace(string(raw))}
	// Two server body shapes (see GlobalExceptionHandler): generic errors carry the
	// human text under "message"; the 402 billing/license guards carry it under
	// "error" (no "message" key). Prefer message, fall back to error — mirrors the FE.
	var parsed struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	if json.Unmarshal(raw, &parsed) == nil {
		if parsed.Message != "" {
			apiErr.Code, apiErr.Message = parsed.Code, parsed.Message
		} else if parsed.Error != "" {
			apiErr.Code, apiErr.Message = parsed.Code, parsed.Error
		}
	}
	return apiErr
}

func (c *Client) postJSON(path string, payload, out any) error {
	return c.Call(http.MethodPost, path, payload, out)
}

// Call sends a JSON request (payload may be nil) and decodes the response
// into out (may be nil), retrying like every other call.
func (c *Client) Call(method, path string, payload, out any) error {
	return c.withRetry(method+" "+path, func() error {
		var body io.Reader
		if payload != nil {
			raw, err := json.Marshal(payload)
			if err != nil {
				return err
			}
			body = bytes.NewReader(raw)
		}
		req, err := c.newRequest(method, path, body)
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := c.JSON.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if err := checkStatus(resp); err != nil {
			return err
		}
		if out == nil {
			return nil
		}
		return json.NewDecoder(resp.Body).Decode(out)
	})
}

func (c *Client) CreateLaunch(req LaunchRequest) (LaunchSession, error) {
	var s LaunchSession
	err := c.postJSON("/api/import/launches", req, &s)
	return s, err
}

type finishRequest struct {
	ExecutionState string `json:"executionState,omitempty"`
	SessionID      string `json:"sessionId,omitempty"`
}

// Finish ends the session; the server ends the launch with its last open session.
func (c *Client) Finish(s LaunchSession, executionState string) error {
	return c.postJSON("/api/import/launches/"+url.PathEscape(s.LaunchUUID)+"/finish",
		finishRequest{ExecutionState: executionState, SessionID: s.SessionID}, nil)
}

// KeepAlive tells the server that a silent session is still running.
func (c *Client) KeepAlive(s LaunchSession) error {
	return c.postJSON("/api/import/launches/"+url.PathEscape(s.LaunchUUID)+
		"/sessions/"+url.PathEscape(s.SessionID)+"/keep-alive", nil, nil)
}

// LogEntry maps to the backend CreateLogEventRequest. Timestamp is ISO-8601 local
// (no offset) so it parses into Java LocalDateTime; Level is a LogLevel name.
type LogEntry struct {
	Timestamp string `json:"timestamp"`
	Level     string `json:"level"`
	Message   string `json:"message"`
	Source    string `json:"source"`
}

const logBatchSize = 500

// AppendLaunchLogs posts launch-scoped log events to POST /api/launches/{id}/logs
// in batches of logBatchSize. Single pass: a failed batch aborts the remainder
// (the endpoint is not idempotent — a re-sent batch would duplicate).
func (c *Client) AppendLaunchLogs(launchID int64, entries []LogEntry) error {
	path := fmt.Sprintf("/api/launches/%d/logs", launchID)
	for start := 0; start < len(entries); start += logBatchSize {
		end := start + logBatchSize
		if end > len(entries) {
			end = len(entries)
		}
		if err := c.postJSON(path, entries[start:end], nil); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) Ledger(launchUUID string) ([]FileResult, error) {
	var out []FileResult
	err := c.withRetry("GET ledger", func() error {
		req, err := c.newRequest(http.MethodGet,
			"/api/import/launches/"+url.PathEscape(launchUUID)+"/files", nil)
		if err != nil {
			return err
		}
		resp, err := c.JSON.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if err := checkStatus(resp); err != nil {
			return err
		}
		out = out[:0]
		return json.NewDecoder(resp.Body).Decode(&out)
	})
	return out, err
}

// ResolveResult mirrors the backend ResolveTestCaseResponse.
type ResolveResult struct {
	DisplayID string `json:"displayId"`
	TestID    string `json:"testId"`
	Name      string `json:"name"`
}

// ResolveTestCase maps a structural fullName to its pretty displayId (suluctl sync-ids).
// A 404 is the normal "no auto-created case for this test" answer → (zero, false, nil), NOT an
// error. Network / 5xx / other-4xx surface as err.
func (c *Client) ResolveTestCase(projectID int64, key string) (ResolveResult, bool, error) {
	var out ResolveResult
	found := true
	err := c.withRetry("GET resolve", func() error {
		found = true
		path := fmt.Sprintf("/api/projects/%d/test-cases/resolve?key=%s", projectID, url.QueryEscape(key))
		req, err := c.newRequest(http.MethodGet, path, nil)
		if err != nil {
			return err
		}
		resp, err := c.JSON.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			found = false
			return nil // terminal, non-retryable, not an error
		}
		if err := checkStatus(resp); err != nil {
			return err
		}
		return json.NewDecoder(resp.Body).Decode(&out)
	})
	if err != nil {
		return ResolveResult{}, false, err
	}
	return out, found, nil
}

// UploadFiles streams the given files as one multipart request (parts named "files",
// file names relative to the results directory). The body is
// streamed via io.Pipe, never buffered whole in RAM. Files that fail to open are
// skipped with a warning: in watch mode a file can legitimately vanish between scan
// and send. Retries rebuild the request and re-read the files from disk.
func (c *Client) UploadFiles(s LaunchSession, files []File) ([]FileResult, error) {
	var out struct {
		Files []FileResult `json:"files"`
	}
	target := "/api/import/launches/" + url.PathEscape(s.LaunchUUID) + "/files"
	if s.SessionID != "" {
		target += "?sessionId=" + url.QueryEscape(s.SessionID)
	}
	err := c.withRetry("upload batch", func() error {
		pr, pw := io.Pipe()
		mw := multipart.NewWriter(pw)
		req, err := c.newRequest(http.MethodPost, target, pr)
		if err != nil {
			pr.Close()
			return err
		}
		go func() {
			pw.CloseWithError(c.writeParts(mw, files))
		}()
		req.Header.Set("Content-Type", mw.FormDataContentType())
		resp, err := c.Uploads.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if err := checkStatus(resp); err != nil {
			return err
		}
		out.Files = nil
		return json.NewDecoder(resp.Body).Decode(&out)
	})
	return out.Files, err
}

// writeParts writes one part per readable file and closes the multipart trailer.
func (c *Client) writeParts(mw *multipart.Writer, files []File) error {
	for _, file := range files {
		f, err := os.Open(file.Path)
		if err != nil {
			c.logf("skipping %s: %v", file.Path, err)
			continue
		}
		part, err := mw.CreateFormFile("files", file.Name)
		if err == nil {
			_, err = io.Copy(part, f)
		}
		f.Close()
		if err != nil {
			mw.Close()
			return err
		}
	}
	return mw.Close()
}
