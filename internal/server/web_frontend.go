//go:build frontend

package server

import (
	"embed"
	"io/fs"
)

// webdist is a build of the Sulu frontend, copied in by
// scripts/build-with-frontend.sh and never committed.
//
//go:embed all:webdist
var embedded embed.FS

// Embedded is the web interface built into the binary.
func Embedded() fs.FS {
	sub, _ := fs.Sub(embedded, "webdist")
	return sub
}

// HasFrontend reports whether this binary carries the real interface.
const HasFrontend = true
