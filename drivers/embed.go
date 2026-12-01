// Package drivers bundles the site specs shipped with WRAPI.
package drivers

import "embed"

// FS holds the bundled *.json specs.
//
//go:embed *.json
var FS embed.FS
