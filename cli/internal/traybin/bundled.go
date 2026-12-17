//go:build traybundle

package traybin

import _ "embed"

// Binary is the menu bar app for this pb's platform.
//
//go:embed pb-tray
var Binary []byte
