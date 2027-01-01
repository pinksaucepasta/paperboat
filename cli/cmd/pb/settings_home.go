package main

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/preferences"
	"github.com/pinksaucepasta/paperboat/shared/selector"
	"github.com/spf13/cobra"
)

// cliSettings is the part of the CLI configuration Settings edits.
type cliSettings struct {
	bar          config.StatusBarConfig
	server       string
	fileFallback bool
}

func cliSettingsOf(cfg *config.Config) cliSettings {
	return cliSettings{bar: cfg.StatusBar, server: cfg.ServerURL, fileFallback: cfg.Auth.AllowFileFallback}
}

// preferenceDraft is what Settings edits: the local preference file and parts of the CLI
// configuration. Changes stay in the draft until Save.
type preferenceDraft struct {
	path          string
	revision      string
	original, doc preferences.Document
	loadErr       error
	replace       bool // the invalid preference file is to be replaced even with nothing else changed
	configPath    string
	saved, edit   cliSettings
	configErr     error // the configuration could not be read: only the screens that edit it need it
	barErr        error // the file's status bar is not in use
}

func openPreferenceDraft(c *cobra.Command) (*preferenceDraft, error) {
	path, err := customizationPath(c)
	if err != nil {
		return nil, err
	}
	revision, err := preferences.Revision(path)
	if err != nil {
		return nil, err
	}
	original, loadErr := loadUsablePreferences(newRootCommand(), path)
	if loadErr != nil {
		if err = showHomeText(c, "Preferences need attention", loadErr.Error()+"\n\nThe original file has not changed. You can open a draft with what pb does not understand at its default, repair the file, or use --no-customization."); err != nil {
			return nil, err
		}
		yes, err := preferenceConfirm(c, "Open a draft?", "Only Save changes will replace the invalid preference file.")
		if err != nil {
			return nil, err
		}
		if !yes {
			return nil, selector.ErrCanceled
		}
		if original.Version != 1 {
			original = preferences.Default()
		}
	}
	d := &preferenceDraft{path: path, revision: revision, original: original, doc: preferences.Clone(original), loadErr: loadErr, replace: loadErr != nil, configPath: configPathFlag(c)}
	cfg, err := config.Load(d.configPath)
	if err != nil {
		d.configErr = err
		return d, nil
	}
	d.configPath, d.barErr = cfg.Path(), cfg.StatusBarProblem()
	d.saved, d.edit = cliSettingsOf(cfg), cliSettingsOf(cfg)
	return d, nil
}

func (d *preferenceDraft) preferenceLines() []string {
	lines := preferenceChanges(d.original, d.doc)
	if d.loadErr != nil && (d.replace || len(lines) > 0) {
		lines = append([]string{"Invalid preference file: replaced"}, lines...)
	}
	return lines
}

// changes is what Save would change, one line each. Empty means there is nothing to save.
func (d *preferenceDraft) changes() []string {
	return append(d.preferenceLines(), cliChanges(d.saved, d.edit)...)
}

func (d *preferenceDraft) discard() {
	d.doc, d.edit, d.replace = preferences.Clone(d.original), d.saved, false
}

func (d *preferenceDraft) save() error {
	if len(d.preferenceLines()) > 0 {
		if err := d.savePreferences(); err != nil {
			return err
		}
	}
	if len(cliChanges(d.saved, d.edit)) == 0 {
		return nil
	}
	// Read again: other settings in this file may have changed since Settings opened.
	cfg, err := config.Load(d.configPath)
	if err != nil {
		return err
	}
	if len(statusBarChanges(d.saved.bar, d.edit.bar)) > 0 {
		cfg.SetStatusBar(d.edit.bar)
	}
	if d.edit.server != d.saved.server {
		if d.edit.server == "" {
			cfg.ServerURL = ""
		} else {
			cfg.SetServer(d.edit.server)
		}
	}
	if d.edit.fileFallback != d.saved.fileFallback {
		cfg.Auth.AllowFileFallback = d.edit.fileFallback
	}
	if err = cfg.Save(); err != nil {
		return err
	}
	d.saved, d.edit = cliSettingsOf(cfg), cliSettingsOf(cfg)
	return nil
}

func (d *preferenceDraft) savePreferences() error {
	err := preferences.Validate(d.doc)
	if err == nil {
		err = validatePreferencesCommands(newRootCommand(), d.doc)
	}
	if err == nil {
		err = preferences.SaveIfUnchanged(d.path, d.doc, d.revision)
	}
	if err != nil {
		return err
	}
	revision, err := preferences.Revision(d.path)
	if err != nil {
		return err
	}
	d.revision, d.original, d.loadErr = revision, preferences.Clone(d.doc), nil
	return nil
}

func settingsItems(c *cobra.Command, draft *preferenceDraft) []selector.Item {
	var items []selector.Item
	if len(draft.changes()) > 0 {
		items = append(items,
			selector.Item{ID: "save", Title: "Save changes", Action: true},
			selector.Item{ID: "discard", Title: "Discard changes", Description: "Go back to what is saved", Action: true})
	}
	workspace, _ := effectiveWorkspace(c)
	return append(items,
		selector.Item{ID: "account", Title: "Account", Description: "Sign in, switch account, sign out"},
		selector.Item{ID: "workspace", Title: "Workspace", Description: workspaceDisplayName(firstNonEmpty(workspace, "personal"))},
		selector.Item{ID: "appearance", Title: "Appearance", Description: draft.doc.TUI.Theme + " theme · " + draft.doc.TUI.Density + " lists · mouse " + draft.doc.TUI.Mouse},
		selector.Item{ID: "shortcuts", Title: "Shortcuts & keys", Description: fmt.Sprintf("%d shortcuts · port shortcut · command defaults · keys", len(draft.doc.Shortcuts))},
		selector.Item{ID: "home", Title: "Home layout", Description: "Reorder or hide home items; list columns"},
		selector.Item{ID: "sync", Title: "Config sync", Description: "Sync your dotfiles across machines"},
		selector.Item{ID: "status-bar", Title: "Status bar", Description: "Terminal status bar look and content"},
		selector.Item{ID: "advanced", Title: "Advanced", Description: "Server, credential fallback, file locations"},
	)
}

func settingsMenu(c *cobra.Command, draft *preferenceDraft) selector.Options {
	options := selector.Options{Context: c.Context(), Title: "Settings", Subtitle: "Preferences are local to this computer", Items: settingsItems(c, draft), Stdin: os.Stdin, Output: c.ErrOrStderr()}
	if changes := draft.changes(); len(changes) > 0 {
		options.Subtitle, options.Lines = "Not saved yet:", changes
	}
	return options
}

// actionHomeSettings is the one Settings screen: account, workspace, local preferences
// (appearance, shortcuts, keys, home layout) and CLI configuration.
func actionHomeSettings(c *cobra.Command) error {
	if err := selector.RequireTerminal(os.Stdin); err != nil {
		return err
	}
	draft, err := openPreferenceDraft(c)
	if err != nil {
		return err
	}
	end := selector.BeginScreen(c.ErrOrStderr())
	defer end()
	return runSettings(c, draft)
}

func runSettings(c *cobra.Command, draft *preferenceDraft) error {
	parentCtx := c.Context()
	defer func() { c.SetContext(preferences.WithContext(parentCtx, draft.original)) }()
	for {
		c.SetContext(preferences.WithContext(parentCtx, draft.doc))
		choice, err := homeDependenciesOf(parentCtx).menu(settingsMenu(c, draft))
		if err == nil {
			err = runSettingsItem(c, draft, choice.Item.ID)
			if !errors.Is(err, selector.ErrInterrupted) {
				if err != nil && !interactiveCanceled(err) {
					if displayErr := showHomeFailure(c, err); displayErr != nil {
						return displayErr
					}
				}
				continue
			}
		} else if !interactiveCanceled(err) && !errors.Is(err, selector.ErrInterrupted) {
			return err
		} else {
			err = nil // Esc or Ctrl+C on Settings itself
		}
		leave, leaveErr := leaveSettings(c, draft)
		if leaveErr != nil {
			return leaveErr
		}
		if leave {
			return err
		}
	}
}

// leaveSettings asks what to do with unsaved changes. False means the person stays in Settings.
func leaveSettings(c *cobra.Command, draft *preferenceDraft) (bool, error) {
	changes := draft.changes()
	if len(changes) == 0 {
		return true, nil
	}
	choice, err := homeDependenciesOf(c.Context()).menu(selector.Options{Context: c.Context(), Title: "Save your changes?", Lines: changes, Selected: "save", Back: "keep editing", Stdin: os.Stdin, Output: c.ErrOrStderr(), Items: []selector.Item{
		{ID: "save", Title: "Save"}, {ID: "discard", Title: "Discard"}, {ID: "keep", Title: "Keep editing"},
	}})
	if interactiveCanceled(err) || errors.Is(err, selector.ErrInterrupted) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	switch choice.Item.ID {
	case "save":
		if err = draft.save(); err != nil {
			return false, showHomeFailure(c, err)
		}
		selector.SetNotice("Settings saved")
	case "discard":
		draft.discard()
		selector.SetNotice("Changes discarded")
	default:
		return false, nil
	}
	return true, nil
}

func runSettingsItem(c *cobra.Command, draft *preferenceDraft, id string) error {
	switch id {
	case "save":
		if err := draft.save(); err != nil {
			return err
		}
		selector.SetNotice("Settings saved")
		return nil
	case "discard":
		draft.discard()
		selector.SetNotice("Changes discarded")
		return nil
	case "account":
		return actionHomeAccount(c)
	case "workspace":
		selected, err := selectWorkspace(c, nil)
		if err != nil {
			return err
		}
		if !selected {
			return selector.ErrCanceled
		}
		return selector.ErrInterrupted // the home screen reopens for the new workspace
	case "appearance":
		return editPreferenceAppearance(c, &draft.doc)
	case "shortcuts":
		return editShortcutsAndKeys(c, &draft.doc)
	case "home":
		return editHomeLayout(c, &draft.doc)
	case "sync":
		return actionHomeConfigSync(c)
	case "status-bar":
		if err := cmp.Or(draft.configErr, draft.barErr); err != nil {
			return err
		}
		return actionHomeStatusBar(c, &draft.edit.bar)
	case "advanced":
		if draft.configErr != nil {
			return draft.configErr
		}
		return actionHomeConfig(c, draft)
	}
	return errors.New("unknown settings item")
}

func editShortcutsAndKeys(c *cobra.Command, doc *preferences.Document) error {
	for {
		choice, err := chooseHomeActionIn(c, "Shortcuts & keys", "What you can type after pb, and the keys pb's screens answer to.", []selector.Item{
			{ID: "shortcuts", Title: "Shortcuts", Description: fmt.Sprintf("%d shortcuts for connect, SSH, files and more", len(doc.Shortcuts))},
			{ID: "favorites", Title: "Pinned shortcuts", Description: "Show your shortcuts at the top of Home"},
			{ID: "defaults", Title: "Command defaults", Description: fmt.Sprintf("%d commands customized · flags you type always win", len(doc.Defaults))},
			{ID: "keys", Title: "Keybindings", Description: "Enter, Esc and Ctrl+C always work"},
		})
		if err != nil {
			return err
		}
		switch choice.ID {
		case "shortcuts":
			err = editPreferenceShortcuts(c, doc)
		case "favorites":
			names := sortedPreferenceNames(doc.Shortcuts)
			if len(names) == 0 {
				selector.SetNotice("Create a shortcut first, then pin it here.")
			} else {
				doc.TUI.Favorites, err = editPreferenceOrder(c, "Pinned shortcuts", names, nil, doc.TUI.Favorites, nil)
			}
		case "defaults":
			err = editPreferenceDefaults(c, doc)
		case "keys":
			err = editPreferenceKeys(c, doc)
		}
		if err != nil && !interactiveCanceled(err) {
			return err
		}
	}
}

func editHomeLayout(c *cobra.Command, doc *preferences.Document) error {
	for {
		choice, err := chooseHomeActionIn(c, "Home layout", "The first screen of pb, and the lists it shows.", []selector.Item{
			{ID: "home", Title: "Home items", Description: "Reorder or hide; Settings always stays"},
			{ID: "fields", Title: "Columns & panels", Description: "Details shown in lists and panels"},
		})
		if err != nil {
			return err
		}
		if choice.ID == "fields" {
			err = editPreferenceFields(c, doc)
		} else {
			err = editHomeItems(c, doc)
		}
		if err != nil && !interactiveCanceled(err) {
			return err
		}
	}
}

func editHomeItems(c *cobra.Command, doc *preferences.Document) error {
	base := homeItems()
	all := make([]string, 0, len(base))
	titles := map[string]string{}
	for _, item := range base {
		all = append(all, item.ID)
		titles[item.ID] = item.Title
	}
	selected, err := editPreferenceOrder(c, "Home items", all, titles, orderedPreferenceIDs(all, doc.TUI.HomeOrder, doc.TUI.HomeHidden), []string{"settings"})
	if err != nil {
		return err
	}
	doc.TUI.HomeOrder, doc.TUI.HomeHidden = selected, []string{}
	for _, id := range all {
		if !slices.Contains(selected, id) {
			doc.TUI.HomeHidden = append(doc.TUI.HomeHidden, id)
		}
	}
	return nil
}
