package statedir

// TODO(l9-p1): stub added by P8 (recipe ENV) so it compiles against the contract; P1 owns statedir and may
// replace these with its hardened helpers at integration.

// ReadRootFile reads a file under root/ with readTrusted's checks (no final symlink, regular, owner
// root/SYSTEM, not writable by others) and a size limit.
func ReadRootFile(path string, limit int64) ([]byte, error) { return readTrusted(path, limit) }

// WriteRootFile replaces a file under root/ atomically, 0600, in a 0700 directory.
func WriteRootFile(path string, data []byte) error { return writeTrusted(path, data) }
