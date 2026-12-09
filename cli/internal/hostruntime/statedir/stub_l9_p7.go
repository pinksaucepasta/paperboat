package statedir

// ReadRootFile and WriteRootFile expose the trusted root/ file helpers to paperboatd's own packages (rootupdate keeps
// root/update/*.json with them). Stub from P7: P1 owns statedir and may rename these at integration.
func ReadRootFile(path string, limit int64) ([]byte, error) { return readTrusted(path, limit) }
func WriteRootFile(path string, data []byte) error          { return writeTrusted(path, data) }
