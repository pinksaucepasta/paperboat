package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/transfername"
)

// receiverNameRefusal names every file the receiving machine's OS cannot store under its name, with the reason, before
// anything is sent: the receiver would otherwise rename it (Windows drops a trailing dot), fail at publication, or make the
// sender wait for an Inbox that can never be written.
func receiverNameRefusal(alias, platform string, sources []filetransfer.Source) error {
	var reasons []string
	seen := map[string]bool{}
	for _, source := range sources {
		// Renaming can give two files one name ("a:b" and "a_b" on Windows): refuse rather than overwrite.
		if seen[source.Basename] {
			reasons = append(reasons, fmt.Sprintf("%q: two files would arrive under this name", source.Basename))
		}
		seen[source.Basename] = true
		if reason := transfername.Refusal(platform, source.Basename); reason != "" {
			reasons = append(reasons, fmt.Sprintf("%q: %s", source.Basename, reason))
		}
		if source.Folder == nil {
			continue
		}
		// A folder is held to the same rules, every file and folder inside it by its path.
		for _, rel := range source.Folder.Paths {
			if reason := transfername.FolderPathRefusal(platform, rel); reason != "" {
				reasons = append(reasons, fmt.Sprintf("%q: %s", source.Basename+"/"+rel, reason))
			}
		}
		paths := map[string]bool{}
		for _, rel := range source.Folder.Paths {
			if paths[rel] {
				reasons = append(reasons, fmt.Sprintf("%q: two entries would arrive under this name", source.Basename+"/"+rel))
				break
			}
			paths[rel] = true
		}
		if reason := transfername.FolderCollision(platform, source.Folder.Paths); reason != "" {
			reasons = append(reasons, fmt.Sprintf("in %q: %s", source.Basename, reason))
		}
	}
	if len(reasons) == 0 {
		return nil
	}
	many := plural(len(reasons))
	if len(reasons) > 5 {
		reasons = append(reasons[:5], fmt.Sprintf("and %d more", len(reasons)-5))
	}
	message := fmt.Sprintf("Nothing was sent: %s cannot store %s. Rename the file%s and send again.", alias, strings.Join(reasons, "; "), many)
	return usageError{err: errors.New(message), publicMessage: message, refusal: true} // the arguments are right, the name is not: no command help
}

func plural(count int) string {
	if count == 1 {
		return ""
	}
	return "s"
}

// teamInboxFileCount counts a request's files; a stored request lists none, only the sealed list's count.
func teamInboxFileCount(request api.TeamInboxRequest) int {
	if len(request.Files) == 0 {
		return request.FileCount
	}
	return len(request.Files)
}

// sealedFilesSummary describes a stored request, whose names and hashes only the sender and the receiving machine see.
func sealedFilesSummary(request api.TeamInboxRequest) (string, bool) {
	if len(request.Files) > 0 || request.FileCount == 0 {
		return "", false
	}
	return fmt.Sprintf("%d encrypted file%s, %s (names appear in the Inbox after delivery)", request.FileCount, plural(request.FileCount), transferSize(request.TotalBytes)), true
}

// approveNameRefusal names every file of a team request this computer cannot store under its name, with the reason: the sender
// checked the addressed machine's OS. A stored request lists no names: the receiving machine checks them on delivery.
func approveNameRefusal(platform string, files []api.TeamInboxFile) error {
	var reasons []string
	for _, file := range files {
		if reason := transfername.Refusal(platform, file.Basename); reason != "" {
			reasons = append(reasons, fmt.Sprintf("%q: %s", file.Basename, reason))
		}
	}
	if len(reasons) == 0 {
		return nil
	}
	message := fmt.Sprintf("Not approved: this computer cannot store %s. Approve it on a machine whose OS can store the name, or ask the sender to rename the file%s and send again.", strings.Join(reasons, "; "), plural(len(reasons)))
	return usageError{err: errors.New(message), publicMessage: message, refusal: true}
}
