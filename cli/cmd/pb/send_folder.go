package main

import (
	"errors"
	"fmt"
	"io"

	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
)

// folderNotice says what a folder send carries and, once, what was left out (links and special files are skipped the
// same way on every OS, as rsync skips them without -l), so nothing is dropped unseen.
func folderNotice(out io.Writer, sources []filetransfer.Source) {
	for _, source := range sources {
		if source.Folder == nil {
			continue
		}
		fmt.Fprintf(out, "Folder %s: %d files, %d folders, %s\n", source.Basename, source.Folder.Files, len(source.Folder.Paths)-source.Folder.Files, transferSize(source.Size))
		for i, skipped := range source.Folder.Skipped {
			if i == 5 {
				fmt.Fprintf(out, "  ... and %d more not sent\n", len(source.Folder.Skipped)-i)
				break
			}
			fmt.Fprintf(out, "  not sent: %s/%s (%s; Paperboat sends files and folders only)\n", source.Basename, skipped.Path, skipped.Kind)
		}
		links := 0
		for _, skipped := range source.Folder.Skipped {
			if skipped.Kind == "symbolic link" {
				links++
			}
		}
		if links > 0 {
			fmt.Fprintf(out, "Skipped %d %s inside %s (links inside a folder are not followed; name a link on the command line to send what it points to)\n", links, map[bool]string{true: "link", false: "links"}[links == 1], source.Basename)
		}
	}
}

// renameNotice prints one line for every name sent under another name because the receiving OS cannot store it.
func renameNotice(out io.Writer, alias string, sources []filetransfer.Source) {
	for _, source := range sources {
		if source.OriginalName != "" {
			fmt.Fprintf(out, "Renamed %q to %q: %s cannot store the original name\n", source.OriginalName, source.Basename, alias)
		}
		if source.Folder == nil {
			continue
		}
		for _, renamed := range source.Folder.Renamed {
			fmt.Fprintf(out, "Renamed %q to %q: %s cannot store the original name\n", source.Basename+"/"+renamed.From, source.Basename+"/"+renamed.To, alias)
		}
	}
}

// folderSuffix is the receipt line's note on a folder: how many files it holds.
func folderSuffix(source filetransfer.Source) string {
	if source.Folder == nil {
		return ""
	}
	return fmt.Sprintf(" (folder, %d files)", source.Folder.Files)
}

// folderChanged names a file that changed while its folder was being sent: the send stopped and nothing was delivered.
func folderChanged(err error) error {
	var changed *filetransfer.SourceChangedError
	if !errors.As(err, &changed) {
		return err
	}
	message := fmt.Sprintf("%s changed while the folder was being sent, so nothing was delivered. Send the folder again when nothing is writing to it.", changed.Path)
	return usageError{err: err, publicMessage: message, refusal: true}
}
