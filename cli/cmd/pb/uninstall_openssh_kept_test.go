package main

import "testing"

func TestKeptOpenSSHMessage(t *testing.T) {
	want := "Kept OpenSSH (C:\\Program Files\\OpenSSH): other programs may use it. Remove it from Settings \u2192 Apps if you don't need it."
	if got := keptOpenSSHMessage(`C:\Program Files\OpenSSH`); got != want {
		t.Fatalf("got %q", got)
	}
}
