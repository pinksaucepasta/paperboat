package main

import "testing"

// asSudoCaller: Windows has no sudo; an elevated test owns what it writes.
func asSudoCaller(*testing.T, string) {}
