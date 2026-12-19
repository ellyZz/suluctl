// Package server is the Local edition: one user, one process, the same /api
// contract the Sulu web interface already speaks. Every response shape here is
// checked against a recording of the real server (testdata/golden).
package server

import (
	"crypto/subtle"
	"database/sql"
	"embed"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"time"
)

//go:embed all:web
var embedded embed.FS

// Embedded is the web interface built into the binary.
func Embedded() fs.FS {
	sub, _ := fs.Sub(embedded, "web")
	return sub
}

const (
	refreshCookie = "sulu_refresh"
	workspaceID   = "00000000-0000-0000-0000-000000000001"
	// The server's LocalDateTime format: no zone.
	timeLayout = "2006-01-02T15:04:05.000000"
)

type obj = map[string]any

// Where unexpected errors are written; the response never carries them.
var logOutput io.Writer = os.Stderr

// New returns the HTTP handler. token is the single credential: the sign-in
// link carries it, the browser keeps it, the CLI reads it from the data dir.
// attachments is the directory uploaded attachment files are kept in.
func New(token string, web fs.FS, db *sql.DB, attachments string) http.Handler {
	d := data{db: db, files: attachments}
	access := &accessTokens{tokens: map[string]accessGrant{}}
	started := time.Now().Format(timeLayout)
	user := obj{"id": 1, "username": "local", "email": "local@localhost", "fullName": "Local user",
		"role": "USER", "enabled": true, "deleted": false, "deletedAt": nil, "totpEnabled": false,
		"locale": "en", "createdAt": started, "updatedAt": started}

	api := http.NewServeMux()
	constant := func(pattern string, body func(r *http.Request) any) {
		api.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) { writeJSON(w, http.StatusOK, body(r)) })
	}
	constant("GET /api/auth/me", func(*http.Request) any { return user })
	constant("GET /api/workspaces", func(*http.Request) any {
		return []obj{{"id": workspaceID, "name": "Local", "slug": "local", "isPublic": false, "role": "OWNER", "createdAt": started}}
	})
	// No plan limits apply to a local instance; the shape is kept for the interface.
	constant("GET /api/workspaces/{id}/effective-plan", func(*http.Request) any {
		const unlimited = 1_000_000
		return obj{"planKey": "PRO", "status": "ACTIVE", "isReadOnly": false, "periodEnd": "2999-12-31",
			"activePromo": nil, "seatsLimit": 1, "seatsUsed": 1,
			"features": obj{"ADVANCED_ANALYTICS": true, "AUDIT_LOG_UI": false, "BULK_EXPORT_XLSX": false,
				"GROUPS": false, "JIRA_INTEGRATION": false, "SAVE_AS_PLAN": false, "SSO_LDAP": false, "SSO_OIDC": false},
			"quotas": obj{"API_TOKENS_PER_USER": 1, "ATTACHMENTS_MB": unlimited, "LOG_RETENTION_DAYS": unlimited,
				"PROJECTS": unlimited, "SAVED_FILTERS_PER_PROJECT": unlimited, "SEATS": 1, "VIEWER_MULTIPLIER": 0, "WORKSPACES_OWNED": 1}}
	})
	constant("GET /api/projects/{id}/members", func(r *http.Request) any {
		return []obj{{"id": 1, "userId": 1, "username": "local", "fullName": "Local user", "role": "OWNER", "roleId": 1,
			"projectId": pathID(r), "projectName": nil, "addedAt": started, "addedByUsername": nil}}
	})
	constant("GET /api/projects/{id}/trees", func(r *http.Request) any {
		return []obj{{"id": 1, "name": "All", "defaultTree": true, "fieldIds": []int{}, "projectId": pathID(r)}}
	})
	// Pages of the pilot ask sections that are not part of it; an empty list keeps them working.
	for _, pattern := range []string{
		"GET /api/projects/{id}/tags", "GET /api/projects/{id}/me/assignments",
		"GET /api/projects/{id}/test-plans", "GET /api/projects/{id}/custom-fields",
		"GET /api/test-cases/{id}/custom-fields",
		"GET /api/launches/project/{id}/environments",
	} {
		constant(pattern, func(*http.Request) any { return []any{} })
	}
	api.HandleFunc("GET /api/projects", d.listProjects)
	api.HandleFunc("POST /api/projects", d.createProject)
	api.HandleFunc("GET /api/projects/card-stats", d.cardStats)
	api.HandleFunc("GET /api/projects/{id}/analytics", d.analytics)
	api.HandleFunc("GET /api/projects/{id}/analytics/kpi", d.kpi)
	api.HandleFunc("GET /api/projects/{id}/analytics/failing-tests", d.failingTests)
	api.HandleFunc("PUT /api/projects/{id}/specifications/sync", d.syncSpecs)
	api.HandleFunc("GET /api/projects/{id}/specifications", d.listSpecs)
	api.HandleFunc("GET /api/specifications/{id}", d.getSpec)
	api.HandleFunc("GET /api/projects/{id}/overview", d.overview)
	api.HandleFunc("POST /api/import/launches", d.importCreate)
	api.HandleFunc("POST /api/import/launches/{uuid}/files", d.importFiles)
	api.HandleFunc("GET /api/import/launches/{uuid}/files", d.importLedger)
	api.HandleFunc("POST /api/import/launches/{uuid}/finish", d.importFinish)
	api.HandleFunc("POST /api/import/runs", d.importRun)
	api.HandleFunc("GET /api/launches/{id}", d.getLaunch)
	// The real API has both /launches/project/{projectId} and /launches/{id}/items;
	// the router cannot tell them apart as patterns, so one handler does.
	api.HandleFunc("GET /api/launches/{id}/{sub}", func(w http.ResponseWriter, r *http.Request) {
		id, sub := r.PathValue("id"), r.PathValue("sub")
		switch {
		case id == "project":
			r.SetPathValue("id", sub)
			d.listLaunches(w, r)
		case sub == "items":
			d.launchItems(w, r)
		case sub == "defects": // not part of the pilot; the launch page still asks
			writeJSON(w, http.StatusOK, []any{})
		default:
			notFound(w, r)
		}
	})
	api.HandleFunc("POST /api/launches/{id}/tree", d.launchTree)
	api.HandleFunc("GET /api/test-results/{id}/history", d.resultHistory)
	api.HandleFunc("GET /api/test-results/{id}/fixtures", d.resultFixtures)
	api.HandleFunc("GET /api/test-results/{id}/logs", d.resultLogs)
	api.HandleFunc("GET /api/test-results/{id}/attachments", d.listAttachments(false))
	api.HandleFunc("GET /api/test-results/{id}/attachments/tree", d.listAttachments(true))
	api.HandleFunc("GET /api/test-results/{id}/attachments/{aid}/download", d.serveAttachment)
	api.HandleFunc("POST /api/test-results/{id}/attachments/{aid}/access-token", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, obj{"token": access.mint(r.PathValue("aid")), "expiresInSeconds": int(accessTokenTTL.Seconds())})
	})
	api.HandleFunc("POST /api/test-cases/search", d.searchCases)
	api.HandleFunc("POST /api/test-cases/folder-tree", d.folderTree)
	api.HandleFunc("GET /api/test-cases/{id}", d.getCase)
	api.HandleFunc("/api/", notFound)

	root := http.NewServeMux()
	root.HandleFunc("GET /signin", func(w http.ResponseWriter, r *http.Request) {
		if !same(r.URL.Query().Get("token"), token) {
			http.Error(w, "This sign-in link is no longer valid. Run `suluctl up` to get the current one.", http.StatusUnauthorized)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: refreshCookie, Value: token, Path: "/api/auth",
			HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: 10 * 365 * 24 * 3600})
		http.Redirect(w, r, "/", http.StatusFound)
	})
	root.HandleFunc("POST /api/auth/refresh", func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(refreshCookie)
		if err != nil || !same(c.Value, token) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		writeJSON(w, http.StatusOK, obj{"accessToken": token})
	})
	root.HandleFunc("POST /api/auth/preflight", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, obj{"deploymentMode": "LOCAL", "billingUiEnabled": false, "registrationEnabled": false,
			"ldapEnabled": false, "oidcEnabled": false, "oidcProviderKind": nil, "oidcProviderLabel": nil})
	})
	// The one read that takes a short-lived token in the address instead of the credential.
	root.HandleFunc("GET /api/test-results/{id}/attachments/{aid}/raw", func(w http.ResponseWriter, r *http.Request) {
		if !access.valid(r.URL.Query().Get("token"), r.PathValue("aid")) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		d.serveAttachment(w, r)
	})
	root.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || !same(bearer, token) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxUpload)
		api.ServeHTTP(w, r)
	})
	// No realtime channel. Answer 404 rather than fall through to the web
	// interface: a 200 here sends the SockJS client into a tight polling loop.
	root.Handle("/ws/", http.NotFoundHandler())
	root.Handle("/", spa(web))
	return root
}

func notFound(w http.ResponseWriter, r *http.Request) {
	fail(w, r, http.StatusNotFound, "not available in the Local edition")
}

func same(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

func pathID(r *http.Request) int64 {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// spa serves the built web interface; a path that is not a file is a
// client-side route and gets index.html.
func spa(web fs.FS) http.Handler {
	files := http.FileServerFS(web)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if info, err := fs.Stat(web, name); name != "" && (err != nil || info.IsDir()) {
			r = r.Clone(r.Context())
			r.URL.Path = "/"
		}
		// The page names its scripts by content hash; a browser that keeps an old
		// page after an upgrade keeps running the old interface. Always revalidate it.
		if r.URL.Path == "/" || strings.HasSuffix(r.URL.Path, ".html") {
			w.Header().Set("Cache-Control", "no-cache")
		}
		files.ServeHTTP(w, r)
	})
}
