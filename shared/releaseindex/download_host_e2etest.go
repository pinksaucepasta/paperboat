//go:build e2etest

package releaseindex

// e2eDownloadHost is the end-to-end suite's local artifact server (host:port), linked in with
// -X .../releaseindex.e2eDownloadHost=. Release builds never set the e2etest tag (TestReleaseBuildsNeverSetE2ETestTag).
var e2eDownloadHost string

// DownloadHost serves every release asset; signatures, digests and lengths are checked exactly as in release builds.
var DownloadHost = func() string {
	if e2eDownloadHost == "" {
		panic("e2etest build without a linked artifact host (-X releaseindex.e2eDownloadHost)")
	}
	return e2eDownloadHost
}()
