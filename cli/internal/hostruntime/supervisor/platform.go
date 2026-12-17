// Package supervisor holds the OS-neutral contract between paperboatd's shared logic (P2 owns
// hostruntimecmd/paperboatd.go, which implements adminapi.Supervisor once for every OS) and the per-OS parts
// (P2: Unix, P6: Windows service wrapper). See CONTRACT.md + FABLE-CONTRACT-REVIEW.md items 1, 8, 10, 16.
package supervisor

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// HostChild is a running `pb daemon __host` started as the login user.
//
// Supervisor pipe (review item 1): on Unix the child gets fd 3, on Windows an inherited handle whose value is in
// PAPERBOAT_SUPERVISOR_HANDLE. The child writes "ready\n" once it serves (the work socket listens and, on a
// paired machine, hostd serves; not signed in / online) and exits when it reads EOF (paperboatd died). Ready() reports that line.
type HostChild interface {
	Ready() <-chan struct{}
	// Sessions delivers the host child's "sessions" requests (contract A1): paperboatd starts the sessions process
	// for it with StartSessions, so every start goes through paperboatd and logs where its own does.
	Sessions() <-chan struct{}
	// AnswerSessions tells the host child how a sessions start it asked for ended (SessionsAnswerLine), within a
	// bounded time, so hostd fails at once with the real cause instead of waiting for an endpoint that never comes.
	AnswerSessions(err error) error
	Done() <-chan struct{} // closed when the process exited
	ExitCode() int
	Stop(ctx context.Context) error // close the pipe, then terminate after the stop limit
	// Retire writes "retire" on the pipe: paperboatd restarts for an update or reinstall and exits without stopping
	// the child, which then hands its hostd over to the next host child instead of stopping at EOF (L15).
	Retire() error
}

// Platform is what each OS gives paperboatd. Every method that touches user/ or RunDir()/user runs the work as
// the login user (review item 8): paperboatd as root never opens, creates, chowns or deletes by path inside them.
type Platform interface {
	// Root reports whether paperboatd runs as root/SYSTEM (false in user mode).
	Root() bool
	// PrepareDirs creates Base, root/ and RunDir() (root 0755) and fchowns user/ and RunDir()/user to the login
	// user by fd (creating them if missing, refusing links). Nothing inside user/ is touched.
	PrepareDirs(install statedir.Install) error
	// StartHost starts `pb daemon __host` as the login user with the full identity drop and the supervisor pipe.
	// enrollment, if non-nil, is written to the child's stdin and then stdin is closed (review item 4).
	StartHost(ctx context.Context, install statedir.Install, enrollment []byte) (HostChild, error)
	// StartSessions runs `pb daemon __sessions` as the login user, detached so it survives paperboatd and unit
	// restarts; a second copy exits 3 on its own lock (review item 10). paperboatd never reads its catalog,
	// connects to its socket or signals a pid from a file.
	StartSessions(ctx context.Context, install statedir.Install) error
	// RepairManagedSSH restores the platform's own managed sshd (Windows: PaperboatSshd, as SYSTEM) for `pb doctor
	// --repair`. Linux and macOS use the system sshd and have nothing to repair.
	RepairManagedSSH(ctx context.Context, install statedir.Install) error
	// StopSessions runs `pb daemon __sessions --stop` as the login user and waits for it.
	StopSessions(ctx context.Context, install statedir.Install) error
	// RunUserDir runs `pb daemon __userdir <op>` (ensure | wipe | machine-proof) as the login user and returns its
	// stdout (bounded). machine-proof prints the signed proof for paperboatd's own control-plane calls (P8).
	RunUserDir(ctx context.Context, install statedir.Install, op string, stdin []byte) ([]byte, error)
	// ParkUserDir (set-user only) moves the old login user's user/ and RunDir()/user out of every login user's reach,
	// each in one rename, without opening anything inside them (Unix: into root/parked and RunDir()/parked, root-only
	// 0700; only the latest parked tree is kept). PrepareDirs and `__userdir ensure` then make fresh ones for the new
	// login user; nothing of the old account's inodes, and no socket it listens on, is ever handed over.
	ParkUserDir() error
	// RestoreUserDir puts back what ParkUserDir moved (set-user, when the new record could not be written).
	RestoreUserDir() error
	// KeepAwake applies or clears the keep-awake policy (absorbed host-service appliers).
	KeepAwake(ctx context.Context, on bool) error
	// Restart replaces the running paperboatd after an update or rollback: Unix syscall.Exec in place (PID 1 in a
	// container must survive, review item 3); Windows exits so SCM recovery restarts it.
	Restart(ctx context.Context) error
}
