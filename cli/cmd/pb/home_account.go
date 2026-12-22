package main

import (
	"errors"
	"os"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/prompt"
	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
	"github.com/spf13/cobra"
)

// actionHomeAccount shows who is signed in on which server, with what can be changed.
func actionHomeAccount(command *cobra.Command) error {
	for {
		d, err := buildDeps(actionContext(command, nil))
		if err != nil {
			return err
		}
		subtitle := "Not signed in"
		items := []selector.Item{{ID: "login", Title: "Sign in", Description: "Approve this computer in your browser"}}
		if _, credentialErr := d.auth.Credential(); credentialErr == nil {
			account := signedInAccount(command)
			subtitle = "Signed in as " + firstNonEmpty(account.Email, account.DisplayName, account.ID)
			items = []selector.Item{
				{ID: "status", Title: "Account details", Description: "Sign-in, server and workspace"},
				{ID: "change-account", Title: "Switch account", Description: "Sign in with another account in your browser"},
				{ID: "logout", Title: "Sign out", Description: "End this computer's sign-in"},
			}
		}
		choice, err := chooseHomeActionIn(command, "Account", subtitle, items)
		if err != nil {
			return err
		}
		switch choice.ID {
		case "status":
			err = runHomeResult(command, []string{"auth", "status"})
		case "login":
			err = executeInteractiveCommand(command, []string{"auth", "login"})
		case "change-account":
			if err = executeInteractiveCommand(command, []string{"auth", "login", "--change-account"}); err == nil {
				return selector.ErrInterrupted // home reopens for the new account
			}
		case "logout":
			err = executeInteractiveCommand(command, []string{"auth", "logout"})
		}
		if err != nil && !interactiveCanceled(err) {
			return err
		}
	}
}

func actionHomeConfig(command *cobra.Command) error {
	for {
		cfg, loadErr := config.Load(configPathFlag(command))
		if loadErr != nil {
			return loadErr
		}
		choice, err := chooseHomeAction(command, "Advanced", []selector.Item{
			{ID: "server", Title: "Paperboat server", Description: orNone(cfg.ServerURL), Search: "edit url endpoint"},
			{ID: "auth", Title: "File credential fallback", Description: onOff(cfg.Auth.AllowFileFallback), Search: "toggle auth credentials"},
			{ID: "path", Title: "Configuration file", Description: cfg.Path()},
		})
		if err != nil {
			return err
		}
		switch choice.ID {
		case "server":
			value, inputErr := prompt.Text(prompt.TextOptions{Title: "Paperboat server", Description: "Control-plane URL used by this CLI", Placeholder: "https://api.example.test", Initial: cfg.ServerURL, Stdin: os.Stdin, Context: command.Context(), Output: command.ErrOrStderr(), Validate: func(value string) error {
				if strings.TrimSpace(value) == "" {
					return nil
				}
				_, normalizeErr := config.NormalizeServerURL(value)
				return normalizeErr
			}})
			if errors.Is(inputErr, prompt.ErrCanceled) {
				continue
			}
			if inputErr != nil {
				return inputErr
			}
			if strings.TrimSpace(value) == "" {
				cfg.ServerURL = ""
			} else {
				cfg.ServerURL, loadErr = config.NormalizeServerURL(value)
				if loadErr != nil {
					return loadErr
				}
			}
			if saveErr := cfg.Save(); saveErr != nil {
				return saveErr
			}
		case "auth":
			cfg.Auth.AllowFileFallback = !cfg.Auth.AllowFileFallback
			if saveErr := cfg.Save(); saveErr != nil {
				return saveErr
			}
		case "path":
			if infoErr := showInformation(command, "Configuration file", cfg.Path(), nil); !errors.Is(infoErr, selector.ErrCanceled) {
				return infoErr
			}
		}
	}
}

func actionHomeStatusBar(command *cobra.Command) error {
	for {
		cfg, err := config.Load(configPathFlag(command))
		if err != nil {
			return err
		}
		choice, err := chooseHomeAction(command, "Status bar", []selector.Item{
			{ID: "mode", Title: "Mode", Description: cfg.StatusBar.Mode},
			{ID: "fullscreen", Title: "Full-screen applications", Description: cfg.StatusBar.Fullscreen},
			{ID: "theme", Title: "Theme", Description: cfg.StatusBar.Theme},
			{ID: "privacy", Title: "Privacy", Description: onOff(cfg.StatusBar.Privacy)},
			{ID: "title", Title: "Terminal title", Description: onOff(cfg.StatusBar.TerminalTitle)},
			{ID: "reset", Title: "Restore defaults", Description: "Reset all status-bar preferences"},
		})
		if err != nil {
			return err
		}
		switch choice.ID {
		case "mode":
			cfg.StatusBar.Mode, err = chooseValue(command, "Status bar mode", cfg.StatusBar.Mode, []string{"auto", "on", "off"})
		case "fullscreen":
			cfg.StatusBar.Fullscreen, err = chooseValue(command, "Full-screen applications", cfg.StatusBar.Fullscreen, []string{"hide", "show"})
		case "theme":
			cfg.StatusBar.Theme, err = chooseValue(command, "Status bar theme", cfg.StatusBar.Theme, []string{"terminal", "dark", "light", "mono"})
		case "privacy":
			cfg.StatusBar.Privacy = !cfg.StatusBar.Privacy
		case "title":
			cfg.StatusBar.TerminalTitle = !cfg.StatusBar.TerminalTitle
		case "reset":
			cfg.StatusBar = config.DefaultStatusBarConfig()
		}
		if errors.Is(err, selector.ErrCanceled) {
			continue
		}
		if err != nil {
			return err
		}
		if err := cfg.Save(); err != nil {
			return err
		}
	}
}

func chooseValue(command *cobra.Command, title, current string, values []string) (string, error) {
	items := make([]selector.Item, 0, len(values))
	for _, value := range values {
		description := ""
		if value == current {
			description = "Current"
		}
		items = append(items, selector.Item{ID: value, Title: value, Description: description})
	}
	choice, err := selector.Choose(selector.Options{Title: title, Items: items, Selected: current, Stdin: os.Stdin, Context: command.Context(), Output: command.ErrOrStderr()})
	return choice.ID, err
}

func onOff(value bool) string {
	if value {
		return "on"
	}
	return "off"
}

func showInformation(command *cobra.Command, title, subtitle string, items []selector.Item) error {
	for {
		choice, err := selector.Choose(selector.Options{Title: title, Subtitle: subtitle, Items: items, Empty: "Nothing else to show", Stdin: os.Stdin, Context: command.Context(), Output: command.ErrOrStderr()})
		if err != nil {
			return err
		}
		if err := showHomeText(command, choice.Title, choice.Description); err != nil && !interactiveCanceled(err) {
			return err
		}
	}
}

func chooseHomeAction(command *cobra.Command, title string, items []selector.Item) (selector.Item, error) {
	return homeDependenciesOf(command.Context()).choose(command, title, items)
}

func defaultChooseHomeAction(command *cobra.Command, title string, items []selector.Item) (selector.Item, error) {
	return chooseHomeActionIn(command, title, "", items)
}

// chooseHomeActionIn is chooseHomeAction with a line of facts under the title.
func chooseHomeActionIn(command *cobra.Command, title, subtitle string, items []selector.Item) (selector.Item, error) {
	result, err := homeDependenciesOf(command.Context()).menu(selector.Options{Title: title, Subtitle: subtitle, Items: items, Stdin: os.Stdin, Context: command.Context(), Output: command.ErrOrStderr()})
	return result.Item, err
}
