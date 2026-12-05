//go:build !e2etest

package main

// e2eCommands is empty outside the e2etest build: the publisher can never mint a throwaway root.
var e2eCommands map[string]func([]string) error
