//go:build !traybundle

package traybin

// Binary is empty: this pb was built without the menu bar app (no traybundle tag).
var Binary []byte
