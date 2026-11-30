package main

import (
	"fmt"
	"io"

	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/shared/clientcaps"

	"github.com/spf13/cobra"
)

// List commands show one bounded page with the server's total instead of loading everything (PQ-04).
// The paging caps come from the server (shared/clientcaps, server/internal/limits); built-in values
// 50 / 200 / 10000 when the server sent none.
func defaultListLimit() int { return clientcaps.Current().ListDefault }
func maxListLimit() int     { return clientcaps.Current().ListMax }

// maxListAll bounds --all: an account's largest list (10,000 machines) in at most 50 server pages.
func maxListAll() int { return clientcaps.Current().ListAll }

func addListPaging(command *cobra.Command) {
	command.Flags().Int("limit", defaultListLimit(), fmt.Sprintf("show at most this many items (1-%d)", maxListLimit()))
	command.Flags().Bool("all", false, fmt.Sprintf("show every item, up to %d", maxListAll()))
}

// listPagingMax is how many items the command reads: --limit, or the --all bound.
func listPagingMax(command *cobra.Command) (int, error) {
	if all, _ := command.Flags().GetBool("all"); all {
		return maxListAll(), nil
	}
	limit, _ := command.Flags().GetInt("limit")
	if limit < 1 || limit > maxListLimit() {
		return 0, usageError{publicMessage: fmt.Sprintf("--limit must be between 1 and %d; use --all for more", maxListLimit())}
	}
	return limit, nil
}

// writeListFooter says when the list shown is not the whole list.
func writeListFooter(writer io.Writer, shown, total int, noun string) {
	if total > shown {
		fmt.Fprintf(writer, "Showing %d of %d %s. Use --limit or --all for more, or narrow the list with --q.\n", shown, total, noun)
	}
}

// commandListPagingMax is listPagingMax for an action run through actionRun.
func commandListPagingMax(ctx *command.Context) (int, error) {
	if selected, ok := ctx.Context.Value(confirmationCommandKey{}).(*cobra.Command); ok {
		return listPagingMax(selected)
	}
	return defaultListLimit(), nil
}

// writePageTotal is the footer of a cursor list, whose next page is printed as a command.
func writePageTotal(writer io.Writer, shown, total int, noun string) {
	if total > shown {
		fmt.Fprintf(writer, "Showing %d of %d %s.\n", shown, total, noun)
	}
}

// readCursorPages reads keyset pages (limit per page at most maxListLimit()) until it holds max items or the server
// has no next page, and returns them with the server's total.
func readCursorPages[T any](max int, page func(limit int, cursor string) (items []T, total int, next string, err error)) ([]T, int, error) {
	var out []T
	total, cursor := 0, ""
	for len(out) < max {
		items, pageTotal, next, err := page(min(max-len(out), maxListLimit()), cursor)
		if err != nil {
			return nil, 0, err
		}
		out, total, cursor = append(out, items...), pageTotal, next
		if cursor == "" || len(items) == 0 {
			break
		}
	}
	return out, total, nil
}

// writeLimitFooter says when the list shown is not the whole list, for lists without a server search.
func writeLimitFooter(writer io.Writer, shown, total int, noun string) {
	if total > shown {
		fmt.Fprintf(writer, "Showing %d of %d %s. Use --limit or --all for more.\n", shown, total, noun)
	}
}
