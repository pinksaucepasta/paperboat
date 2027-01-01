//go:build js && wasm

package main

import "github.com/pinksaucepasta/paperboat/cli/internal/browserterminal"

func main() { browserterminal.Serve() }
