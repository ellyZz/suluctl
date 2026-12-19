package cmd

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/ellyZz/suluctl/internal/server"
)

// Up implements `suluctl up`: the Local edition, served on this machine until
// interrupted. Exit code: 1 = could not start, 2 = usage error.
func Up(args []string, out, errW io.Writer) int {
	var host, dataDir, frontend string
	var port int
	var newLink bool

	home, _ := os.UserHomeDir()
	fl := flag.NewFlagSet("up", flag.ContinueOnError)
	fl.SetOutput(errW)
	fl.IntVar(&port, "port", 8484, "port to listen on")
	fl.StringVar(&host, "host", "127.0.0.1", "address to listen on; anything but the default exposes the instance to the network")
	fl.StringVar(&dataDir, "data", filepath.Join(home, ".sulu"), "data directory")
	fl.StringVar(&frontend, "frontend", "", "directory of a built Sulu web interface (default: the one built into this binary)")
	fl.BoolVar(&newLink, "new-link", false, "issue a new sign-in link; the previous one stops working")
	if err := fl.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	token, err := loadToken(dataDir, newLink)
	if err != nil {
		fmt.Fprintln(errW, err)
		return 1
	}
	web := server.Embedded()
	if frontend != "" {
		if _, err := os.Stat(filepath.Join(frontend, "index.html")); err != nil {
			fmt.Fprintf(errW, "--frontend %q has no index.html\n", frontend)
			return 2
		}
		web = os.DirFS(frontend)
	}

	db, err := server.OpenDB(filepath.Join(dataDir, "sulu.db"))
	if err != nil {
		fmt.Fprintln(errW, err)
		return 1
	}
	defer db.Close()

	addr := net.JoinHostPort(host, fmt.Sprint(port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		fmt.Fprintf(errW, "cannot listen on %s: %v\nIs `suluctl up` already running? Otherwise choose another port with --port.\n", addr, err)
		return 1
	}
	fmt.Fprintf(out, "Sulu is running. Open this link to sign in:\n\n  http://%s/signin?token=%s\n\nData: %s\nPress Ctrl-C to stop.\n", addr, token, dataDir)
	if err := http.Serve(ln, server.New(token, web, db, filepath.Join(dataDir, "attachments"))); err != nil {
		fmt.Fprintln(errW, err)
		return 1
	}
	return 0
}

// loadToken returns the instance's single credential, creating it on first
// start. The file is readable by its owner only: the CLI reads it from here.
func loadToken(dataDir string, renew bool) (string, error) {
	path := filepath.Join(dataDir, "token")
	if !renew {
		if data, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(data)) != "" {
			return strings.TrimSpace(string(data)), nil
		} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	token := hex.EncodeToString(raw)
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return "", err
	}
	return token, os.WriteFile(path, []byte(token+"\n"), 0o600)
}
