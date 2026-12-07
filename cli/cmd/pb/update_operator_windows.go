//go:build windows

package main

// updateRunsAsOperator has nothing to do on Windows.
func updateRunsAsOperator(string) error { return nil }
