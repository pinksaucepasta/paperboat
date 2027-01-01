package main

import (
	"context"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/shared/prompt"
	"github.com/pinksaucepasta/paperboat/shared/selector"
	"github.com/spf13/cobra"
	"io"
	"os"
)

func actionHomeSentFiles(command *cobra.Command) error {
	for {
		view, err := waitForHome(command, homeDataFor(command), "Sent files")
		if err != nil {
			return err
		}
		items := receiverItems(command.Context(), view)
		choice, only, err := pickIn(command, selector.Options{Title: "Sent files", Subtitle: "To which machine?", Items: items, Empty: "No other machine can receive files yet. Add one with pb machine add."})
		if err != nil {
			return err
		}
		err = actionHomeTransferHistory(command, choice.ID, choice.Title)
		if only {
			return err
		}
		if err != nil && !interactiveCanceled(err) {
			if err := showHomeFailure(command, err); err != nil {
				return err
			}
		}
	}
}
func actionHomeTransferHistory(parent *cobra.Command, machineID, title string) error {
	// Reuse the CLI's native authorization and lease ownership for discovery.
	root := newRootCommand()
	root.SetContext(parent.Context())
	for _, name := range []string{"config", "server", "workspace"} {
		if flag := parent.Flags().Lookup(name); flag != nil && flag.Value.String() != "" {
			if err := root.PersistentFlags().Set(name, flag.Value.String()); err != nil {
				return err
			}
		}
	}
	command, _, err := root.Find([]string{"send", "list"})
	if err != nil {
		return err
	}
	// Initialize inherited flags exactly as Cobra does before a normal invocation.
	command.Flags().AddFlagSet(root.PersistentFlags())
	if err := command.Flags().Set("on", machineID); err != nil {
		return err
	}
	var client transferHistory
	var lease io.Closer
	// The connection outlives the loading page, so only leaving that page early ends it.
	connected, disconnect := context.WithCancel(parent.Context())
	defer disconnect()
	command.SetContext(connected)
	if err := homeLoading(parent, "Sent files", "Connecting to "+title, func(ctx context.Context) (err error) {
		defer context.AfterFunc(ctx, disconnect)()
		client, _, lease, err = transferClientForCommand(command, nil)
		return err
	}); err != nil {
		return err
	}
	defer lease.Close()
	defer client.Close()
	offset := 0
	history := []int{}
	query, state := "", ""
	for {
		page, err := homeLoad(parent, "Sent files", "Loading transfers", func(ctx context.Context) (filetransfer.HistoryPage, error) {
			return client.ListPage(ctx, "", 50, offset, query, state)
		})
		if err != nil {
			return err
		}
		items := []selector.Item{}
		byID := map[string]filetransfer.Manifest{}
		for _, item := range page.Items {
			about := item.State + " · " + formatTransferBytes(item.Size)
			if item.Sender != "" {
				about += " · from " + item.Sender
			}
			items = append(items, selector.Item{ID: item.TransferID, Title: item.Basename, Description: about})
			byID[item.TransferID] = item
		}
		// Refresh, search, paging and the default destination are keys, not list rows.
		keys := []selector.Key{{Key: "ctrl+r", Action: "refresh", Desc: "refresh"}, {Key: "ctrl+l", Action: "filter", Desc: "search all"}, {Key: "ctrl+d", Action: "default", Desc: "make default", Row: true}}
		if page.Pagination.NextOffset != nil {
			keys = append(keys, selector.Key{Key: "right", Action: "next", Desc: "next page"})
		}
		if len(history) > 0 {
			keys = append(keys, selector.Key{Key: "left", Action: "previous", Desc: "previous page"})
		}
		selection, err := homeDependenciesOf(parent.Context()).menu(selector.Options{Context: parent.Context(), Title: "Files sent to " + title, Subtitle: "Newest first", Items: items, Empty: "No files sent to " + title + " yet. Send files on Home sends some.", Select: "open", Keys: keys, Stdin: os.Stdin, Output: parent.ErrOrStderr()})
		if err != nil {
			return err
		}
		choice := selection.Item
		if selection.Action != "" {
			choice = selector.Item{ID: selection.Action}
		}
		switch choice.ID {
		case "refresh":
			offset = 0
			history = nil
		case "next":
			history = append(history, offset)
			offset = *page.Pagination.NextOffset
		case "previous":
			offset = history[len(history)-1]
			history = history[:len(history)-1]
		case "default":
			if err := runHomeResult(parent, []string{"send", "destination", "set", machineID}); err != nil {
				return err
			}
		case "filter":
			nextQuery, err := prompt.Text(prompt.TextOptions{Context: parent.Context(), Title: "File name or transfer ID", Initial: query, Stdin: os.Stdin, Output: parent.ErrOrStderr()})
			if interactiveCanceled(err) {
				continue
			}
			if err != nil {
				return err
			}
			nextState, err := prompt.Text(prompt.TextOptions{Context: parent.Context(), Title: "Transfer state", Description: "Empty matches all states", Initial: state, Stdin: os.Stdin, Output: parent.ErrOrStderr()})
			if interactiveCanceled(err) {
				continue
			}
			if err != nil {
				return err
			}
			query, state = nextQuery, nextState
			offset = 0
			history = nil
		default:
			item := byID[choice.ID]
			actions := []selector.Item{{ID: "details", Title: "Details", Description: item.State}}
			if item.State == "created" || item.State == "uploading" || item.State == "pending" {
				actions = append(actions, selector.Item{ID: "cancel", Title: "Cancel", Description: "Stop sending the whole batch"})
			}
			action, _, err := pickIn(parent, selector.Options{Title: item.Basename, Items: actions})
			if interactiveCanceled(err) {
				continue
			}
			if err != nil {
				return err
			}
			if action.ID == "details" {
				err = showHomeText(parent, item.Basename, fmt.Sprintf("Transfer: %s\nState: %s\nSize: %d bytes\nCommitted: %d bytes\nResult: %s\nReceipt: %s", item.TransferID, item.State, item.Size, item.CommittedOffset, item.ResultCode, item.ReceiptPath))
			} else {
				yes, confirmErr := prompt.Confirm(prompt.ConfirmOptions{Context: parent.Context(), Title: "Cancel this transfer batch?", Description: item.Basename + ": files that have not arrived are not sent.", Stdin: os.Stdin, Output: parent.ErrOrStderr()})
				if interactiveCanceled(confirmErr) {
					continue
				}
				if confirmErr != nil {
					return confirmErr
				}
				if !yes {
					continue
				}
				err = homeLoading(parent, "Sent files", "Canceling transfer", func(ctx context.Context) error { return client.Cancel(ctx, item.TransferID) })
			}
			if err != nil && !interactiveCanceled(err) {
				if err := showHomeFailure(parent, err); err != nil {
					return err
				}
			}
		}
	}
}
