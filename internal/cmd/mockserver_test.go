package cmd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// mockSulu implements the import endpoints with an in-memory ledger. By default
// it is an older server; with sessionID set it answers like one that has sessions.
type mockSulu struct {
	mu            sync.Mutex
	srv           *httptest.Server
	finished      bool
	failFiles     int // make the next N /files requests answer 500 (outage simulation)
	reject413Next int // make the next N /files requests answer 413
	failLogs      int // make the next N /logs requests answer 500 (outage simulation)
	finishReq     map[string]string
	createReq     map[string]any
	ledger        []map[string]string
	uploads       int
	logs          []map[string]any
	logPosts      int
	sessionID     string
	fileSessions  []string // sessionId of every /files request
	keepAlives    int
	answers       map[string][]string // file name → its next answers, "STATUS" or "STATUS CODE: text"
	kinds         map[string]string   // file name → kind, when not ALLURE_RESULT
}

func newMockSulu(t *testing.T) *mockSulu {
	t.Helper()
	m := &mockSulu{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/import/launches", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.createReq = map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&m.createReq)
		m.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		answer := map[string]any{"launchUuid": "mock-uuid", "launchId": 42}
		if m.sessionID != "" {
			answer["sessionId"], answer["resumed"] = m.sessionID, false
		}
		_ = json.NewEncoder(w).Encode(answer)
	})
	mux.HandleFunc("POST /api/import/launches/mock-uuid/files", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.failFiles > 0 {
			m.failFiles--
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if m.reject413Next > 0 {
			m.reject413Next--
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			_, _ = w.Write([]byte(`{"timestamp":"x","status":413,"error":"Payload Too Large","message":"Maximum upload size exceeded","path":"/api/import/launches/mock-uuid/files"}`))
			return
		}
		if m.finished {
			w.WriteHeader(http.StatusConflict)
			// real wire shape: generic ErrorResponse — the marker is a prefix of "message", no "code" field
			_, _ = w.Write([]byte(`{"timestamp":"2026-06-12T10:00:00","status":409,"error":"Conflict","message":"IMPORT_LAUNCH_FINISHED: launch already finished; files are no longer accepted","path":"/api/import/launches/mock-uuid/files"}`))
			return
		}
		m.uploads++
		m.fileSessions = append(m.fileSessions, r.URL.Query().Get("sessionId"))
		if err := r.ParseMultipartForm(64 << 20); err != nil {
			t.Error(err)
		}
		var rows []map[string]string
		for _, fh := range r.MultipartForm.File["files"] {
			row := map[string]string{"fileName": fh.Filename, "kind": "ALLURE_RESULT", "status": "PARSED"}
			if k := m.kinds[fh.Filename]; k != "" {
				row["kind"] = k
			}
			if next := m.answers[fh.Filename]; len(next) > 0 {
				row["status"], row["error"], _ = strings.Cut(next[0], " ")
				m.answers[fh.Filename] = next[1:]
			}
			if !strings.HasPrefix(row["error"], "NOT_STORED") { // such a file leaves no trace
				m.ledger = append(m.ledger, row)
			}
			rows = append(rows, row)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"files": rows})
	})
	mux.HandleFunc("POST /api/import/launches/mock-uuid/sessions/{session}/keep-alive", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		if r.PathValue("session") != m.sessionID {
			t.Errorf("keep-alive for session %q", r.PathValue("session"))
		}
		m.keepAlives++
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /api/import/launches/mock-uuid/finish", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.finished = true
		m.finishReq = map[string]string{}
		_ = json.NewDecoder(r.Body).Decode(&m.finishReq)
	})
	mux.HandleFunc("GET /api/import/launches/mock-uuid/files", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(m.ledger)
	})
	mux.HandleFunc("POST /api/launches/42/logs", func(w http.ResponseWriter, r *http.Request) {
		var batch []map[string]any
		_ = json.NewDecoder(r.Body).Decode(&batch)
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.failLogs > 0 {
			m.failLogs--
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		m.logPosts++
		m.logs = append(m.logs, batch...)
	})
	m.srv = httptest.NewServer(mux)
	t.Cleanup(m.srv.Close)
	return m
}

// neutralizeEnv keeps the real SULU_* and CI environment out of hermetic tests:
// they themselves run in GitHub Actions.
func neutralizeEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"SULU_URL", "SULU_TOKEN", "SULU_PROJECT_ID", "SULU_LAUNCH_NAME", "SULU_LAUNCH_UUID",
		"SULU_RUN_KEY", "SULU_SUITE", "SULU_VARIANT", "SULU_BRANCH", "SULU_PR_NUMBER", "GITHUB_ACTIONS", "GITLAB_CI"} {
		t.Setenv(k, "")
	}
}

func hasLine(out, substr string) bool { return strings.Contains(out, substr) }
