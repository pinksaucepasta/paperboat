//go:build !e2etest

package releaseindex

// DownloadHost serves every release asset (host[:port]); a constant outside the e2etest build.
const DownloadHost = "github.com"
