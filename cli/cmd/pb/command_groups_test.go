package main

import "testing"

func TestEveryRootCommandHasAHelpGroup(t *testing.T) {
	root := newRootCommand()
	for _, command := range root.Commands() {
		if command.IsAvailableCommand() && command.GroupID == "" {
			t.Errorf("pb %s is in no group of rootCommandGroups", command.Name())
		}
	}
}
