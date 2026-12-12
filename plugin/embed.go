// Package plugin is the WRAPI plugin for agent harnesses; its chain templates
// are compiled into the binary as well.
package plugin

import (
	"embed"
	"io/fs"
)

//go:embed chains/*.md skills/*/SKILL.md
var files embed.FS

// Chains holds the bundled chain templates.
func Chains() fs.FS { return sub("chains") }

// Skills holds the plugin's skills as NAME/SKILL.md, for harnesses that
// load skills from a directory but have no plugins.
func Skills() fs.FS { return sub("skills") }

func sub(dir string) fs.FS {
	s, err := fs.Sub(files, dir)
	if err != nil {
		panic(err) // the directory is compiled in
	}
	return s
}
