package web

import (
	"embed"
	"io/fs"
)

//go:embed admin/*
var embeddedAdmin embed.FS

// AdminFS returns the embedded filesystem rooted at web/admin.
func AdminFS() (fs.FS, error) {
	return fs.Sub(embeddedAdmin, "admin")
}
