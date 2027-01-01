package atomicfile

import "io"

// SyncBytes bounds how much unwritten data one large copy leaves to the kernel: flushing it all at once can
// stall other processes on a slow disk for seconds.
const SyncBytes = 8 << 20

// WriteSyncer is a destination that can flush its written data to disk.
type WriteSyncer interface {
	io.Writer
	Sync() error
}
