package main

import (
	"testing"

	"github.com/spf13/cobra"
)

// A file in the Inbox can be called anything: its name after "--" never becomes a flag.
func TestAFileNamedLikeAFlagIsAFile(t *testing.T) {
	command := &cobra.Command{Use: "send"}
	command.Flags().String("server", "https://api.example.test", "")
	name := "--server=https://other.example.test"
	if err := command.ParseFlags([]string{"--", name}); err != nil {
		t.Fatal(err)
	}
	c := actionContext(command, command.Flags().Args())
	if got := c.String("server"); got != "https://api.example.test" {
		t.Fatalf("server = %q", got)
	}
	if got := c.Args().First(); got != name {
		t.Fatalf("argument = %q", got)
	}
}
