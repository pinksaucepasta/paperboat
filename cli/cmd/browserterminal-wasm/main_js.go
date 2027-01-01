//go:build js && wasm

// Command browserterminal-wasm is the console's terminal client, built for js/wasm; the client itself is
// internal/browserterminal.
package main

import "github.com/pinksaucepasta/paperboat/cli/internal/browserterminal"

func main() { browserterminal.Serve() }
