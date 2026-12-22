//go:build tools

// Package tools tracks build-time module pins that are not imported by the
// default build. It keeps the selected tcell v3 major version pinned in
// go.mod until the TUI imports it directly.
package tools

import _ "github.com/gdamore/tcell/v3"
