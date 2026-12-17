//go:build windows

package main

import (
	"slices"
	"testing"
)

// The menu has no console to share: a pb child it starts must not open a window.
func TestTrayCommandStartsPbWithoutAWindow(t *testing.T) {
	command := trayCommand(t.Context(), `C:\Program Files\Paperboat\bin\pb.exe`, "login", "--json")
	if !slices.Equal(command.Args, []string{`C:\Program Files\Paperboat\bin\pb.exe`, "login", "--json"}) {
		t.Fatalf("arguments %q", command.Args)
	}
	if command.SysProcAttr == nil || !command.SysProcAttr.HideWindow || command.SysProcAttr.CreationFlags&0x08000000 == 0 { // CREATE_NO_WINDOW
		t.Fatalf("process attributes %+v: the child would show a console window", command.SysProcAttr)
	}
}
