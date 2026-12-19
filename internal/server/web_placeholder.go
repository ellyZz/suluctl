//go:build !frontend

package server

import (
	"embed"
	"io/fs"
)

// Without the "frontend" build tag the binary carries only a page that says
// how to supply the interface. The Sulu frontend is not part of this
// repository: scripts/build-with-frontend.sh puts a build of it in place and
// compiles with the tag.
//
//go:embed all:web
var embedded embed.FS

// Embedded is the web interface built into the binary.
func Embedded() fs.FS {
	sub, _ := fs.Sub(embedded, "web")
	return sub
}

// HasFrontend reports whether this binary carries the real interface.
const HasFrontend = false
