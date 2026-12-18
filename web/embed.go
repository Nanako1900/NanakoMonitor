package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var distEmbedFS embed.FS

// DistFS returns the embedded frontend build directory (web/dist).
func DistFS() (fs.FS, error) {
	return fs.Sub(distEmbedFS, "dist")
}
