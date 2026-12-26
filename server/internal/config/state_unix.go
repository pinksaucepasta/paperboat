//go:build unix

package config

import (
	"errors"
	"os"
	"syscall"
)

// openNoFollow opens a file for reading and fails on a symlink, so the checks made on the open file are about the
// file that is read, not one swapped in after an Lstat.
func openNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) // NONBLOCK: a planted FIFO must not hang the open
}

// ownedByUs reports whether the current user or root owns the file; anyone else could have planted it.
func ownedByUs(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && (st.Uid == uint32(os.Geteuid()) || st.Uid == 0)
}

// holdState marks the state directory as in use by this process until it ends or runs another program in its place. It
// waits for a process that is replacing the keys there.
func holdState(dir string) (*os.File, error) {
	d, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	if err := flock(d, syscall.LOCK_SH); err != nil {
		return nil, errors.Join(err, d.Close())
	}
	return d, nil
}

// aloneWithState runs change while no other process holds the directory, and answers ErrStateShared when one does.
func aloneWithState(held *os.File, change func() error) error {
	err := flock(held, syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		err = ErrStateShared
	}
	if err == nil {
		err = change()
	}
	return errors.Join(err, flock(held, syscall.LOCK_SH))
}

func flock(f *os.File, how int) error {
	for {
		if err := syscall.Flock(int(f.Fd()), how); !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}
