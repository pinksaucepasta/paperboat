package main

import (
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/pinksaucepasta/paperboat/cli/internal/preferences"
	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
	"github.com/spf13/cobra"
)

// preferenceDraft is the local preference file being edited in Settings: changes stay in
// the draft until Save changes, and leaving with unsaved changes asks first.
type preferenceDraft struct {
	path          string
	revision      string
	original, doc preferences.Document
	loadErr       error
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
	original, loadErr := preferences.Load(path)
	if loadErr == nil {
		loadErr = validatePreferencesCommands(newRootCommand(), original)
	}
	if loadErr != nil {
		if err = showHomeText(c, "Preferences need attention", loadErr.Error()+"\n\nThe original file has not changed. You can start a new draft from defaults, repair the file, or use --no-customization."); err != nil {
			return nil, err
		}
		yes, err := preferenceConfirm(c, "Start a draft from defaults?", "Only Save changes will replace the invalid preference file.")
		if err != nil {
			return nil, err
		}
		if !yes {
			return nil, selector.ErrCanceled
		}
		original = preferences.Default()
	}
	return &preferenceDraft{path: path, revision: revision, original: original, doc: preferences.Clone(original), loadErr: loadErr}, nil
}

func (d *preferenceDraft) dirty() bool { return d.loadErr != nil || preferenceDirty(d.original, d.doc) }

func (d *preferenceDraft) save() error {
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
	if draft.dirty() {
		items = append(items, selector.Item{ID: "save", Title: "Save changes", Description: "Save your appearance, shortcut and layout changes", Action: true})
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
	parentCtx := c.Context()
	defer func() { c.SetContext(preferences.WithContext(parentCtx, draft.original)) }()
	end := selector.BeginScreen(c.ErrOrStderr())
	defer end()
	for {
		c.SetContext(preferences.WithContext(parentCtx, draft.doc))
		subtitle := "Preferences are local to this computer"
		if draft.dirty() {
			subtitle = "Unsaved changes · Esc asks before discarding"
		}
		choice, err := selector.Choose(selector.Options{Context: c.Context(), Title: "Settings", Subtitle: subtitle, Items: settingsItems(c, draft), Stdin: os.Stdin, Output: c.ErrOrStderr()})
		if interactiveCanceled(err) || errors.Is(err, selector.ErrInterrupted) {
			if !draft.dirty() {
				return nil
			}
			yes, confirmErr := preferenceConfirm(c, "Discard unsaved changes?", "Your saved preferences stay as they are.")
			if confirmErr != nil && !interactiveCanceled(confirmErr) {
				return confirmErr
			}
			if yes {
				draft.doc = preferences.Clone(draft.original)
				return nil
			}
			continue
		}
		if err != nil {
			return err
		}
		if err = runSettingsItem(c, draft, choice.ID); errors.Is(err, selector.ErrInterrupted) {
			return err
		}
		if err != nil && !interactiveCanceled(err) {
			if displayErr := showHomeFailure(c, err); displayErr != nil {
				return displayErr
			}
		}
	}
}

func runSettingsItem(c *cobra.Command, draft *preferenceDraft, id string) error {
	switch id {
	case "save":
		if err := draft.save(); err != nil {
			return err
		}
		selector.SetNotice("Settings saved")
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
		return actionHomeStatusBar(c)
	case "advanced":
		return actionHomeConfig(c)
	}
	return errors.New("unknown settings item")
}

func editShortcutsAndKeys(c *cobra.Command, doc *preferences.Document) error {
	for {
		choice, err := chooseHomeAction(c, "Shortcuts & keys", []selector.Item{
			{ID: "shortcuts", Title: "Shortcuts", Description: fmt.Sprintf("%d shortcuts for connect, SSH, files and more", len(doc.Shortcuts))},
			{ID: "favorites", Title: "Pinned shortcuts", Description: "Show your shortcuts at the top of Home"},
			{ID: "ports", Title: "Port shortcut", Description: "pb 3000 → " + doc.PortAction},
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
				err = showHomeText(c, "Pinned shortcuts", "Create a shortcut first, then pin it here.")
			} else {
				doc.TUI.Favorites, err = editPreferenceOrder(c, "Pinned shortcuts", names, nil, doc.TUI.Favorites, nil)
			}
		case "ports":
			var value string
			if value, err = preferencePick(c, "When you type a port number", []string{"preview", "tunnel"}, doc.PortAction); err == nil {
				doc.PortAction = value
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
		choice, err := chooseHomeAction(c, "Home layout", []selector.Item{
			{ID: "home", Title: "Home items", Description: "Reorder or hide; Settings always stays"},
			{ID: "fields", Title: "Columns & panels", Description: "Details shown in lists and preview panels"},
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
