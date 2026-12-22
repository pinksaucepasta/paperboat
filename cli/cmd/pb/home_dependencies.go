package main

import (
	"context"
	"io"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/clip"
	"github.com/pinksaucepasta/paperboat/cli/internal/prompt"
	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
	"github.com/spf13/cobra"
)

// homeDependencies are the edges of the interactive home screen that tests replace.
type homeDependencies struct {
	newRoot    func() *cobra.Command                      // a fresh command tree for each action the menu runs
	showText   func(*cobra.Command, string, string) error // the full-screen viewer for a result
	choose     func(*cobra.Command, string, []selector.Item) (selector.Item, error)
	menu       func(selector.Options) (selector.Result, error) // a menu with its own rows, keys and refresh
	backend    func(*cobra.Command) (*api.Client, error)
	confirm    func(prompt.ConfirmOptions) (bool, error)
	promptText func(prompt.TextOptions) (string, error)
	copy       func(io.Writer, string) bool // clip.Copy: the clipboard of the person at the terminal
	loading    func(*cobra.Command, string, string, func(context.Context) error) error
	loadFailed func(command *cobra.Command, title string, err error) error // nil: try again
}

func defaultHomeDependencies() homeDependencies {
	return homeDependencies{newRoot: newRootCommand, showText: renderHomeText, choose: defaultChooseHomeAction, menu: selector.ChooseWithAction, backend: backendForCommand, confirm: prompt.Confirm, promptText: prompt.Text, copy: clip.Copy, loading: defaultHomeLoading, loadFailed: defaultLoadFailed}
}

func homeDependenciesOf(ctx context.Context) homeDependencies {
	return dependenciesIn(ctx, defaultHomeDependencies)
}

// showHomeText shows a result in the home screen's viewer.
func showHomeText(command *cobra.Command, title, content string) error {
	return homeDependenciesOf(command.Context()).showText(command, title, content)
}
