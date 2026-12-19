package cmd

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadToken(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	first, err := loadToken(dir, false)
	if err != nil || len(first) != 64 {
		t.Fatalf("first start: %q %v", first, err)
	}
	info, err := os.Stat(filepath.Join(dir, "token"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("token file must be owner-only: %v %v", info.Mode().Perm(), err)
	}
	if again, _ := loadToken(dir, false); again != first {
		t.Error("a restart must keep the token, or the browser is signed out")
	}
	renewed, _ := loadToken(dir, true)
	if renewed == first {
		t.Error("--new-link must replace the token")
	}
	if kept, _ := loadToken(dir, false); kept != renewed {
		t.Error("the renewed token must persist")
	}
}

// A second `suluctl up` must recognise its own server on the port, and nothing else.
func TestIsLocalInstance(t *testing.T) {
	if !isLocalInstance(localInstance(t).URL) {
		t.Error("the Local server was not recognised")
	}
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"deploymentMode":"SAAS"}`))
	}))
	defer other.Close()
	if isLocalInstance(other.URL) {
		t.Error("another program on the port was taken for the Local server")
	}
	other.Close()
	if isLocalInstance(other.URL) {
		t.Error("a closed port was taken for the Local server")
	}
}
