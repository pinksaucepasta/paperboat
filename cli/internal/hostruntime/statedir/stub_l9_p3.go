package statedir

import "errors"

// Stubs for P1's functions (contract B8) so P3's `pb daemon __userdir` compiles; removed at integration.

var errUserDirStub = errors.New("statedir: user directory operations are not implemented yet (l9-p1)")

// UserDirEnsure creates user/ subdirectories as the login user (P1).
func UserDirEnsure() error { return errUserDirStub }

// UserDirWipe removes everything inside user/ as the login user (P1).
func UserDirWipe() error { return errUserDirStub }
