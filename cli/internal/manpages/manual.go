// Package manpages carries pb's man pages inside the authenticated executable.
package manpages

import (
	"embed"

	"github.com/pinksaucepasta/paperboat/shared/clidocs/maninstall"
)

//go:embed man/man1/*.1
var manuals embed.FS

var pages = maninstall.Set{Program: "pb", Pages: manuals}

// Install writes this binary's man pages to a man root (not its man1 subdirectory). A failed invocation can be retried.
func Install(directory string) error {
	return failure("Manual installation did not finish; some pages may already be installed. Retry pb install.", pages.Install(directory))
}

// Remove removes the pages Install wrote and nothing else.
func Remove(directory string) error {
	return failure("Owned manual removal did not finish. Retry pb uninstall after checking file permissions.", pages.Remove(directory))
}

// failure keeps paths out of the message; the cause stays available to errors.Is.
func failure(message string, cause error) error {
	if cause == nil {
		return nil
	}
	return manualFailure{message: message, cause: cause}
}

type manualFailure struct {
	message string
	cause   error
}

func (e manualFailure) Error() string { return e.message }
func (e manualFailure) Unwrap() error { return e.cause }
