package machineguard

import "context"

// TODO(l9-p5, l9-p6): compile stubs for the removed separate guard service. P5 (hostinstall Unix,
// hostruntimecmd/service_unix.go trust reinstall, service/service.go) and P6 (hostinstall Windows) delete their
// callers; the integrator then deletes this file. Nothing here installs anything.

// UnitSet was a build's guard unit files; the guard has no units any more.
type UnitSet struct {
	Files    map[string]string
	Revision int
}

// Undo was the rollback of a guard installation; there is nothing to roll back.
type Undo struct{}

func (*Undo) Restore(context.Context) error { return nil }
func (*Undo) Discard()                      {}

// Install installs nothing: paperboatd runs the guard in-process (RunInProcess).
func Install(context.Context, string, string, *UnitSet) (*Undo, error) { return &Undo{}, nil }

// Units are the guard's unit files: none.
func Units() map[string]string { return nil }
