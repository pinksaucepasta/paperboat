package main

import (
	"errors"
	"os"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/shared/prompt"
	"github.com/pinksaucepasta/paperboat/shared/selector"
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
		choice, only, err := pickIn(command, selector.Options{Title: "Account", Subtitle: subtitle, Items: items})
		if err != nil {
			return err
		}
		switch choice.ID {
		case "status":
			err = runHomeResult(command, []string{"auth", "status"})
		case "login":
			if err = executeInteractiveCommand(command, []string{"login"}); err != nil && only {
				return err
			}
		case "change-account":
			if err = executeInteractiveCommand(command, []string{"login", "--change-account"}); err == nil {
				return selector.ErrInterrupted // home reopens for the new account
			}
		case "logout":
			err = executeInteractiveCommand(command, []string{"logout"})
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
			{ID: "path", Title: "Configuration file", Description: cfg.Path() + " · Enter copies it"},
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
				server, err := config.NormalizeServerURL(value)
				if err != nil {
					return err
				}
				cfg.SetServer(server)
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
			copyText(command, cfg.Path())
		}
	}
}

// statusBarPrivacyNote says what the privacy setting hides; the command help says the same.
const statusBarPrivacyNote = "machine and session names (terminal title too), credits and storage, for example while you share your screen"

func statusBarItems(bar config.StatusBarConfig) []selector.Item {
	mode := map[string]string{"auto": "shown when the terminal can draw it", "on": "same as auto: shown when the terminal can draw it", "off": "no status bar"}
	fullscreen := map[string]string{"hide": "the bar goes away while an app such as vim or htop fills the screen", "show": "the bar stays while an app such as vim or htop fills the screen"}
	theme := map[string]string{"terminal": "your terminal's own colors", "dark": "light text on black", "light": "black text on white", "mono": "no colors"}
	title := "the window title stays as it is"
	if bar.TerminalTitle {
		title = "the window title names the machine and session"
	}
	return []selector.Item{
		{ID: "mode", Title: "Mode", Description: bar.Mode + " · " + mode[bar.Mode]},
		{ID: "fullscreen", Title: "Full-screen applications", Description: bar.Fullscreen + " · " + fullscreen[bar.Fullscreen]},
		{ID: "theme", Title: "Theme", Description: bar.Theme + " · " + theme[bar.Theme]},
		{ID: "privacy", Title: "Hide private details", Description: onOff(bar.Privacy) + " · " + statusBarPrivacyNote},
		{ID: "title", Title: "Terminal title", Description: onOff(bar.TerminalTitle) + " · " + title},
		{ID: "reset", Title: "Restore defaults", Description: "Reset all status-bar preferences"},
	}
}

// actionHomeStatusBar edits the status bar of the Settings draft.
func actionHomeStatusBar(command *cobra.Command, bar *config.StatusBarConfig) error {
	for {
		choice, err := chooseHomeAction(command, "Status bar", statusBarItems(*bar))
		if err != nil {
			return err
		}
		var value string
		switch choice.ID {
		case "mode":
			if value, err = preferencePick(command, "Status bar mode", []string{"auto", "on", "off"}, bar.Mode); err == nil {
				bar.Mode = value
			}
		case "fullscreen":
			if value, err = preferencePick(command, "Full-screen applications", []string{"hide", "show"}, bar.Fullscreen); err == nil {
				bar.Fullscreen = value
			}
		case "theme":
			if value, err = preferencePick(command, "Status bar theme", []string{"terminal", "dark", "light", "mono"}, bar.Theme); err == nil {
				bar.Theme = value
			}
		case "privacy":
			bar.Privacy = !bar.Privacy
		case "title":
			bar.TerminalTitle = !bar.TerminalTitle
		case "reset":
			*bar = config.DefaultStatusBarConfig()
		}
		if err != nil && !interactiveCanceled(err) {
			return err
		}
	}
}

func onOff(value bool) string {
	if value {
		return "on"
	}
	return "off"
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
