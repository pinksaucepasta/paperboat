//go:build !js || !wasm

package main

// The page's terminal client is internal/browserterminal; as a program it exists for js/wasm only.
func main() {}
