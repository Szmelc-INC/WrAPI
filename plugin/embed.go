// Package plugin is the WRAPI plugin for agent harnesses; its chain templates
// are compiled into the binary as well.
package plugin

import (
	"embed"
	"io/fs"
)

//go:embed chains/*.md
var files embed.FS

// Chains holds the bundled chain templates.
func Chains() fs.FS {
	sub, err := fs.Sub(files, "chains")
	if err != nil {
		panic(err) // the directory is compiled in
	}
	return sub
}
