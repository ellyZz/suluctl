package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
)

const testToken = "test-token"

var testWeb = fstest.MapFS{
	"index.html":    {Data: []byte("<html>app</html>")},
	"assets/app.js": {Data: []byte("console.log(1)")},
}

func newServer(t *testing.T) http.Handler {
	t.Helper()
	db, err := OpenDB(filepath.Join(t.TempDir(), "sulu.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return New(testToken, testWeb, db, t.TempDir())
}

type golden struct {
	Method string
	Path   string
	Status int
	Body   any
}

func loadGolden(t *testing.T, name string) golden {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "golden", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var g golden
	if err := json.Unmarshal(data, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

func do(h http.Handler, method, target string, authed bool, cookie string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader("{}"))
	if authed {
		req.Header.Set("Authorization", "Bearer "+testToken)
	}
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: refreshCookie, Value: cookie})
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// sameShape reports where got differs in structure from want: a missing or
// extra key, or a value of another JSON type. Values themselves may differ,
// and null matches anything (the recording cannot show a nullable field's type).
func sameShape(path string, want, got any) []string {
	if want == nil || got == nil {
		return nil
	}
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			return []string{path + ": want an object"}
		}
		var diffs []string
		for k, wv := range w {
			gv, ok := g[k]
			if !ok {
				diffs = append(diffs, path+"."+k+": missing")
				continue
			}
			diffs = append(diffs, sameShape(path+"."+k, wv, gv)...)
		}
		for k := range g {
			if _, ok := w[k]; !ok {
				diffs = append(diffs, path+"."+k+": not in the real response")
			}
		}
		return diffs
	case []any:
		g, ok := got.([]any)
		if !ok {
			return []string{path + ": want an array"}
		}
		if len(w) > 0 && len(g) > 0 {
			return sameShape(path+"[0]", w[0], g[0])
		}
		return nil
	}
	if reflect.TypeOf(want) != reflect.TypeOf(got) {
		return []string{path + ": type differs from the real response"}
	}
	return nil
}

// Every endpoint served so far answers with the status and the structure the
// real server recorded for the same request.
func TestMatchesRealServer(t *testing.T) {
	h := newServer(t)
	for _, name := range []string{
		"auth_me", "auth_preflight", "workspaces", "effective_plan", "members", "trees",
		"project_tags", "me_assignments", "test_plans", "custom_fields", "test_case_custom_fields",
		"launch_defects", "launch_environments",
	} {
		t.Run(name, func(t *testing.T) {
			g := loadGolden(t, name)
			rec := do(h, g.Method, g.Path, true, "")
			if rec.Code != g.Status {
				t.Fatalf("%s %s: status %d, real server %d", g.Method, g.Path, rec.Code, g.Status)
			}
			var got any
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("not JSON: %v\n%s", err, rec.Body)
			}
			if diffs := sameShape("body", g.Body, got); len(diffs) > 0 {
				t.Errorf("%s %s\n  %s", g.Method, g.Path, strings.Join(diffs, "\n  "))
			}
			if list, ok := g.Body.([]any); ok && len(list) == 0 {
				if gl, _ := got.([]any); len(gl) != 0 {
					t.Errorf("real server returns an empty list here, got %v", got)
				}
			}
		})
	}
}

func TestCredentialRequired(t *testing.T) {
	h := newServer(t)
	g := loadGolden(t, "unauthenticated")
	for _, target := range []string{g.Path, "/api/auth/me", "/api/anything/else"} {
		rec := do(h, "GET", target, false, "")
		if rec.Code != g.Status || rec.Body.Len() != 0 {
			t.Errorf("GET %s without a credential: %d %q, real server %d with an empty body", target, rec.Code, rec.Body, g.Status)
		}
	}
	req := httptest.NewRequest("GET", "/api/auth/me", nil)
	req.Header.Set("Authorization", "Bearer wrong")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("wrong token: %d", rec.Code)
	}
}

func TestSignInLinkThenRefresh(t *testing.T) {
	h := newServer(t)

	if rec := do(h, "GET", "/signin?token=wrong", false, ""); rec.Code != http.StatusUnauthorized || rec.Header().Get("Set-Cookie") != "" {
		t.Fatalf("a wrong link must be refused without a cookie: %d", rec.Code)
	}
	rec := do(h, "GET", "/signin?token="+testToken, false, "")
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/" {
		t.Fatalf("sign-in: %d → %q", rec.Code, rec.Header().Get("Location"))
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != refreshCookie || !cookies[0].HttpOnly ||
		cookies[0].SameSite != http.SameSiteStrictMode || cookies[0].Path != "/api/auth" {
		t.Fatalf("cookie must match the real server's (HttpOnly, SameSite=Strict, Path=/api/auth): %+v", cookies)
	}

	g := loadGolden(t, "auth_refresh")
	rec = do(h, g.Method, g.Path, false, cookies[0].Value)
	var got any
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if rec.Code != g.Status || len(sameShape("body", g.Body, got)) > 0 {
		t.Fatalf("refresh: %d %s", rec.Code, rec.Body)
	}
	if rec := do(h, "POST", "/api/auth/refresh", false, ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("refresh without the cookie: %d", rec.Code)
	}
	if rec := do(h, "POST", "/api/auth/refresh", false, "stale"); rec.Code != http.StatusUnauthorized {
		t.Errorf("refresh with a stale cookie: %d", rec.Code)
	}
}

func TestUnknownAPIPathIs404(t *testing.T) {
	rec := do(newServer(t), "GET", "/api/billing/invoices", true, "")
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "Local edition") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestRealtimeChannelIsAbsent(t *testing.T) {
	h := newServer(t)
	for _, target := range []string{"/ws/info", "/ws/895/kixl4b1z/xhr", "/ws/iframe.html"} {
		if rec := do(h, "GET", target, false, ""); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s: %d — anything but 404 makes the SockJS client poll in a tight loop", target, rec.Code)
		}
	}
}

func TestServesTheWebInterface(t *testing.T) {
	h := newServer(t)
	for target, want := range map[string]string{
		"/":                   "<html>app</html>",
		"/assets/app.js":      "console.log(1)",
		"/app/launches/10":    "<html>app</html>", // a client-side route
		"/app/specifications": "<html>app</html>",
		"/assets":             "<html>app</html>", // a directory is not a page
	} {
		rec := do(h, "GET", target, false, "")
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("GET %s: %d %q", target, rec.Code, rec.Body)
		}
		// After an upgrade the browser must fetch the page again, or it keeps the old interface.
		if isPage := want == "<html>app</html>"; (rec.Header().Get("Cache-Control") == "no-cache") != isPage {
			t.Errorf("GET %s: Cache-Control %q", target, rec.Header().Get("Cache-Control"))
		}
	}
}
