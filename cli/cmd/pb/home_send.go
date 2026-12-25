package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/fileindex"
	"github.com/pinksaucepasta/paperboat/shared/selector"
	"github.com/spf13/cobra"
)

// receivesFiles reports whether this computer may send files to machine.
func receivesFiles(machine api.UserMachine, currentMachine string) bool {
	return machine.ID != currentMachine && machine.Capabilities.FileReceive.Configured && !machine.PolicyOff("files")
}

// actionHomeSend sends files: to the given machine when it can receive them, else to one that is chosen
// (without asking when there is only one).
func actionHomeSend(command *cobra.Command, machine api.UserMachine) error {
	if machine.ID != "" && machine.Capabilities.FileReceive.Configured {
		if current, _ := configuredMachineID(); receivesFiles(machine, current) {
			return actionHomeSendToMachine(command, machine)
		}
	}
	receiver, err := chooseReceiver(command)
	if err != nil {
		return err
	}
	return actionHomeSendToMachine(command, receiver)
}

// sendFromScreen is `pb send` without a path: pick the files, and the machine unless --to names it.
func sendFromScreen(command *cobra.Command) error {
	defer selector.BeginScreen(command.ErrOrStderr())()
	var machine api.UserMachine
	refs, _ := command.Flags().GetStringArray("to")
	if severalMachines(refs) {
		return actionHomeSendTo(command, strings.Join(refs, ", "), refs)
	}
	if name := strings.Join(refs, ""); name != "" {
		view, err := waitForHome(command, homeDataFor(command), "Send files")
		if err != nil {
			return friendlyCommandError(err)
		}
		if machine, err = resolveUserMachineIn(view.machines, name); err != nil {
			client, clientErr := backendClient(actionContext(command, nil))
			if clientErr != nil {
				return friendlyCommandError(err)
			}
			if machine, err = phoneIfNotFound(command.Context(), client, name, machine, err); err != nil {
				return friendlyCommandError(err)
			}
			return api.PhoneRefusal(machine) // names the command that sends to it
		}
	}
	return actionHomeSend(command, machine)
}

func chooseReceiver(command *cobra.Command) (api.UserMachine, error) {
	view, err := waitForHome(command, homeDataFor(command), "Send files")
	if err != nil {
		return api.UserMachine{}, friendlyCommandError(err)
	}
	items := receiverItems(command.Context(), view)
	if len(items) == 1 {
		receiver, _ := view.machine(items[0].ID)
		return receiver, nil
	}
	choice, err := homeDependenciesOf(command.Context()).menu(selector.Options{Context: command.Context(), Title: "Send to which machine?", Items: items, Empty: "No other machine can receive files yet. Add one with pb machine add.", Stdin: os.Stdin, Output: command.ErrOrStderr()})
	if err != nil {
		return api.UserMachine{}, err
	}
	receiver, _ := view.machine(choice.Item.ID)
	return receiver, nil
}

func receiverItems(ctx context.Context, view homeView) []selector.Item {
	var items []selector.Item
	for _, item := range machineItems(ctx, view) {
		item.ID = strings.TrimPrefix(item.ID, "machine:")
		if machine, _ := view.machine(item.ID); receivesFiles(machine, view.currentMachine) {
			items = append(items, item)
		}
	}
	return items
}

func actionHomeSendToMachine(command *cobra.Command, machine api.UserMachine) error {
	return actionHomeSendTo(command, machine.Alias, []string{machine.ID})
}

// actionHomeSendTo picks what to send: the files here are listed, typing searches the home folder,
// and a dropped or pasted path is offered as it is. refs are the --to values of the send, name what a person calls them.
func actionHomeSendTo(command *cobra.Command, name string, refs []string) error {
	directory, err := os.Getwd()
	if err != nil {
		return err
	}
	// Without a home folder there is nothing more to search, but the files here can still be sent.
	home, homeErr := os.UserHomeDir()
	cachePath, cacheErr := fileindex.CachePath()
	indexErr := errors.Join(homeErr, cacheErr)
	// The index of the last run is searched at once; a new one is made beside it and arrives as a refresh.
	var indexed []string
	if indexErr == nil {
		indexed, _ = fileindex.Load(home, cachePath)
		fileindex.RefreshInBackground(command.Context(), home, cachePath)
	} else {
		errorreport.Current().ObserveFailure(command.Context(), "paperboat-cli", "send", "command", "command_failed", indexErr)
	}
	items := sendItems(directory, home, indexed)
	var dropped []string
	selection, err := homeDependenciesOf(command.Context()).menu(selector.Options{
		Context: command.Context(), Stdin: os.Stdin, Output: command.ErrOrStderr(),
		Title: "Send to " + name, Subtitle: "Files in " + shortPath(directory, home) + ". Type to search your home folder, or drop files here.",
		Items: items, Select: "send", Empty: "No files here. Type to search, or drop files here.",
		Typed: func(value string) []selector.Item {
			if !looksLikePath(value) {
				return nil
			}
			var err error
			if dropped, err = droppedFilePaths(expandHome(value, home)); err != nil {
				return nil
			}
			title := shortPath(dropped[0], home)
			if len(dropped) > 1 {
				title += fmt.Sprintf(" and %d more", len(dropped)-1)
			}
			return []selector.Item{{ID: "typed", Title: title, Description: "Send this path", Action: true}}
		},
		RefreshEvery: time.Second,
		Refresh: func(ctx context.Context) ([]selector.Item, error) {
			if indexErr == nil && fileindex.RefreshReady(cachePath) {
				fresh, err := fileindex.Current(ctx, home, cachePath)
				if err != nil {
					return nil, err
				}
				items = sendItems(directory, home, fresh)
			}
			return items, nil
		},
	})
	if err != nil {
		return err
	}
	chosen := []string{selection.Item.ID}
	if selection.Item.ID == "typed" {
		chosen = dropped
	}
	args := append([]string{"send"}, chosen...)
	for _, ref := range refs {
		args = append(args, "--to", ref)
	}
	if yes, _ := command.Flags().GetBool("yes"); yes {
		args = append(args, "--yes")
	}
	if err := executeInteractiveCommand(command, args); err != nil {
		return err
	}
	sent := filepath.Base(chosen[0])
	if len(chosen) > 1 {
		sent = fmt.Sprintf("%d items", len(chosen))
	}
	selector.SetNotice("Sent " + sent + " to " + name + ".")
	return nil
}

// sendItems lists the files and folders of the current directory; the indexed ones are found by typing.
func sendItems(directory, home string, indexed []string) []selector.Item {
	entries, _ := os.ReadDir(directory)
	items := make([]selector.Item, 0, len(entries)+len(indexed))
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		item := selector.Item{ID: filepath.Join(directory, entry.Name()), Title: entry.Name()}
		if entry.IsDir() {
			item.Description = "folder"
		} else if info, err := entry.Info(); err == nil && info.Mode().IsRegular() {
			item.Description = formatTransferBytes(info.Size())
		} else {
			continue
		}
		items = append(items, item)
	}
	for _, path := range indexed {
		if filepath.Dir(path) != directory {
			items = append(items, selector.Item{ID: path, Title: shortPath(path, home), Hidden: true})
		}
	}
	return items
}

// looksLikePath tells a dropped or pasted path from a search.
func looksLikePath(value string) bool {
	value = strings.TrimLeft(strings.TrimSpace(value), `'"`)
	return filepath.IsAbs(value) || strings.HasPrefix(value, "~") || strings.HasPrefix(value, ".")
}

func expandHome(value, home string) string {
	if rest, ok := strings.CutPrefix(strings.TrimSpace(value), "~"); ok && (rest == "" || os.IsPathSeparator(rest[0])) {
		return home + rest
	}
	return value
}

func shortPath(path, home string) string {
	if relative, err := filepath.Rel(home, path); err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return filepath.Join("~", relative)
	}
	return path
}
