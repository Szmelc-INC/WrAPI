// Package packaging bundles files the binary can install by itself.
package packaging

import _ "embed"

// Unit is the systemd user unit, with the packaged binary path.
//
//go:embed wrapi.service
var Unit string

// UnitExec is the path in Unit that stands for the binary.
const UnitExec = "/usr/bin/wrapi"
