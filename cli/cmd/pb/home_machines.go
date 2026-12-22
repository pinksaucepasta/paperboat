package main

import (
	"cmp"
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/prompt"
	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
	"github.com/pinksaucepasta/paperboat/shared/machinename"
	"github.com/spf13/cobra"
)

// actionHomeMachines is the menu of every machine, as `pb machine` and `pb environments` open it.
func actionHomeMachines(command *cobra.Command) error {
	return machinesMenu(command, homeDataFor(command))
}

func machinesMenu(command *cobra.Command, home *homeData) error {
	selected := ""
	for {
		view, err := waitForHome(command, home, "Machines")
		if err != nil {
			return friendlyCommandError(err)
		}
		ctx := command.Context()
		rows := func() []selector.Item {
			return append(machineItems(ctx, home.snapshot()), selector.Item{ID: "add-machine", Title: "+ Add machine", Description: "Connect another computer", Search: "new pair enroll", Action: true})
		}
		subtitle := "Enter opens a terminal"
		if len(view.machines) == 0 {
			subtitle = "No machines yet. Add this or another computer."
		}
		selection, err := homeDependenciesOf(ctx).menu(selector.Options{
			Context: ctx, Stdin: os.Stdin, Output: command.ErrOrStderr(), Title: "Machines", Subtitle: subtitle, Items: rows(), Selected: selected, Select: "connect",
			Refresh: func(refreshCtx context.Context) ([]selector.Item, error) {
				err := home.refresh(refreshCtx)
				return rows(), err
			},
			RefreshEvery: homeRefreshEvery,
			Keys:         []selector.Key{{Key: "tab", Action: "actions", Desc: "actions"}, {Key: "ctrl+t", Action: "send", Desc: "send files"}, {Key: "ctrl+f", Action: "pin", Desc: "pin"}, {Key: "ctrl+r", Action: "refresh", Desc: "refresh"}},
		})
		if err != nil {
			return err
		}
		selected = selection.Item.ID
		if err = runHomeSelection(command, home, selection); errors.Is(err, selector.ErrInterrupted) {
			return err
		}
		if err != nil && !interactiveCanceled(err) {
			if err := showHomeFailure(command, err); err != nil {
				return err
			}
		}
	}
}

// chooseTerminalMachine asks which machine to connect to and returns its ID.
func chooseTerminalMachine(command *cobra.Command, title string) (string, error) {
	view, err := waitForHome(command, homeDataFor(command), title)
	if err != nil {
		return "", friendlyCommandError(err)
	}
	view.machines = terminalHostMachines(view.machines)
	choice, err := homeDependenciesOf(command.Context()).menu(selector.Options{Context: command.Context(), Title: title, Items: machineItems(command.Context(), view), Empty: "No machine is online with its terminal on. See pb ls, or add one with pb machine add.", Select: "connect", Stdin: os.Stdin, Output: command.ErrOrStderr()})
	return strings.TrimPrefix(choice.Item.ID, "machine:"), err
}

// waitForHome shows the loading screen only while the first load runs.
func waitForHome(command *cobra.Command, home *homeData, title string) (homeView, error) {
	return homeLoad(command, title, "Loading machines", home.wait)
}

// openMachine opens a terminal on a machine that can give one, and its menu otherwise or when asked.
func openMachine(command *cobra.Command, home *homeData, machine api.UserMachine, actions bool) error {
	defer home.expire()
	if !actions && machine.Online && machine.ID != home.snapshot().currentMachine && terminalHostError(machine) == nil {
		return executeInteractiveCommand(command, []string{"connect", machine.ID, "new"})
	}
	client, err := home.backend()
	if err != nil {
		return err
	}
	return machineMenu(command, client, machine)
}

func actionHomeSessions(command *cobra.Command) error {
	home := homeDataFor(command)
	view, err := waitForHome(command, home, "Sessions")
	if err != nil {
		return friendlyCommandError(err)
	}
	client, err := home.backend()
	if err != nil {
		return err
	}
	return sessionsMenu(command, client, "Sessions", "Your sessions on every machine, newest first", true, func(ctx context.Context) ([]machineSession, error) {
		return listMachineSessionsForMachines(ctx, client, view.machines)
	})
}

// sessionsMenu lists sessions from one source: Enter goes back to a session, Tab opens its actions.
func sessionsMenu(command *cobra.Command, client *api.Client, title, subtitle string, withShared bool, load func(context.Context) ([]machineSession, error)) error {
	for {
		var favorites favoriteSet
		sessions, err := homeLoad(command, title, "Loading sessions", func(ctx context.Context) (sessions []machineSession, err error) {
			var group sync.WaitGroup
			var favoritesErr error
			group.Go(func() { favorites, favoritesErr = loadFavorites(ctx, client) })
			sessions, err = load(ctx)
			group.Wait()
			return sessions, cmp.Or(err, favoritesErr)
		})
		if err != nil {
			return friendlyCommandError(err)
		}
		selection, err := homeDependenciesOf(command.Context()).menu(sessionsMenuOptions(command, title, subtitle, withShared, sessions, favorites, load))
		if err != nil {
			return err
		}
		if err = runSessionSelection(command, client, sessions, favorites, selection); errors.Is(err, selector.ErrInterrupted) {
			return err
		}
		if err != nil && !interactiveCanceled(err) {
			if err := showHomeFailure(command, err); err != nil {
				return err
			}
		}
	}
}

func sessionsMenuOptions(command *cobra.Command, title, subtitle string, withShared bool, sessions []machineSession, favorites favoriteSet, load func(context.Context) ([]machineSession, error)) selector.Options {
	rows := func(sessions []machineSession) []selector.Item {
		sessions = slices.Clone(sessions)
		slices.SortStableFunc(sessions, func(a, b machineSession) int {
			return cmp.Or(compareFavorites(a.session.State == "running", b.session.State == "running"),
				compareFavorites(favorites.IsFavorite("session", machineSessionFavoriteID(a)), favorites.IsFavorite("session", machineSessionFavoriteID(b))))
		})
		items := make([]selector.Item, 0, len(sessions)+1)
		for _, entry := range sessions {
			items = append(items, machineSessionIdentificationItem(command.Context(), entry, favorites))
		}
		if withShared {
			items = append(items, sharedWithMeItem)
		}
		return items
	}
	return selector.Options{
		Context: command.Context(), Stdin: os.Stdin, Output: command.ErrOrStderr(), Title: title, Subtitle: subtitle, Items: rows(sessions), Select: "resume",
		Empty: "No sessions yet. Open a terminal on a machine to start one.",
		Refresh: func(ctx context.Context) ([]selector.Item, error) {
			fresh, err := load(ctx)
			return rows(fresh), err
		},
		RefreshEvery: homeServerEvery,
		Keys:         []selector.Key{{Key: "tab", Action: "actions", Desc: "actions"}, {Key: "ctrl+f", Action: "pin", Desc: "pin"}, {Key: "ctrl+r", Action: "refresh", Desc: "refresh"}},
	}
}

func runSessionSelection(command *cobra.Command, client *api.Client, sessions []machineSession, favorites favoriteSet, selection selector.Result) error {
	if selection.Item.ID == sharedWithMeItem.ID {
		return actionHomeSharedSessions(command)
	}
	index := slices.IndexFunc(sessions, func(entry machineSession) bool { return machineSessionFavoriteID(entry) == selection.Item.ID })
	if selection.Action == "refresh" || index < 0 { // the menu reloads; a row that came with a refresh is there the next time
		return nil
	}
	entry := sessions[index]
	id := machineSessionFavoriteID(entry)
	switch {
	case selection.Action == "pin":
		return homeLoading(command, "Pin", "Saving", func(ctx context.Context) error {
			return setFavorite(ctx, client, "session", id, !favorites.IsFavorite("session", id))
		})
	case selection.Action == "actions" || entry.session.State == "closed":
		return actionHomeSessionActions(command, entry.target, entry.session)
	}
	return attachSession(command, entry)
}

func attachSession(command *cobra.Command, entry machineSession) error {
	return executeInteractiveCommand(command, []string{"session", "attach", entry.target.id, entry.session.ID})
}

type machineSession struct {
	target  environmentTarget
	session api.TerminalSession
}

// listMachineSessionsForMachines lists the caller's sessions on the given terminal hosts with one
// catalog request (stored rows, no live host probes): one request per machine took tens of seconds
// on accounts with many machines.
func listMachineSessionsForMachines(ctx context.Context, client *api.Client, machines []api.UserMachine) ([]machineSession, error) {
	targets := make(map[string]environmentTarget, len(machines))
	for _, machine := range machines {
		if machine.Capabilities.TerminalHost.Configured {
			targets[machine.ID] = environmentTarget{kind: environmentUserMachine, id: machine.ID, name: machine.Alias}
		}
	}
	if len(targets) == 0 {
		return nil, nil
	}
	catalog, err := client.SharedTerminalSessionsFiltered(ctx, url.Values{"owner": {"mine"}, "live": {"false"}})
	if err != nil {
		return nil, err
	}
	sessions := make([]machineSession, 0, len(catalog))
	for _, item := range catalog {
		target, listed := targets[item.Target.MachineID]
		if !listed {
			continue
		}
		sessions = append(sessions, catalogSession(item, target))
	}
	sortSessionsByActivity(sessions)
	return sessions, nil
}

func catalogSession(item api.SharedTerminalSession, target environmentTarget) machineSession {
	return machineSession{target: target, session: api.TerminalSession{
		ID: item.ID, Name: item.Name, Title: item.Title, Machine: item.Machine, StartedIn: item.StartedIn,
		CurrentDirectory: item.CurrentDirectory, ForegroundProcess: item.ForegroundProcess,
		State: item.State, IsDefault: item.IsDefault, LastActiveAt: item.LastActiveAt,
		CreatedAt: item.CreatedAt, UpdatedAt: item.UpdatedAt,
	}}
}

func sortSessionsByActivity(sessions []machineSession) {
	slices.SortStableFunc(sessions, func(a, b machineSession) int { return b.activity().Compare(a.activity()) })
}

func (s machineSession) activity() time.Time {
	if s.session.LastActiveAt != nil {
		return *s.session.LastActiveAt
	}
	if !s.session.UpdatedAt.IsZero() {
		return s.session.UpdatedAt
	}
	return s.session.CreatedAt
}

// sharedWithMeItem ends the all-sessions list: sessions teammates shared with you.
var sharedWithMeItem = selector.Item{ID: "shared-with-me", Title: "Shared with me", Description: "Sessions teammates shared with you", Action: true}

func machineSessionFavoriteID(entry machineSession) string {
	return entry.target.id + ":" + entry.session.ID
}

// machineMenu is everything one machine can do.
func machineMenu(command *cobra.Command, client *api.Client, machine api.UserMachine) error {
	for {
		action, err := chooseMachineHomeAction(command, machine)
		if errors.Is(err, selector.ErrCanceled) {
			return nil
		}
		if err != nil {
			return err
		}
		err = runMachineAction(command, client, &machine, action.ID)
		if errors.Is(err, selector.ErrInterrupted) {
			return err
		}
		if err != nil && !interactiveCanceled(err) {
			if err := showHomeFailure(command, err); err != nil {
				return err
			}
		}
	}
}

func runMachineAction(command *cobra.Command, client *api.Client, machine *api.UserMachine, action string) error {
	switch action {
	case "terminal":
		return executeInteractiveCommand(command, []string{"connect", machine.ID, "new"})
	case "sessions":
		target := environmentTarget{kind: environmentUserMachine, id: machine.ID, name: machine.Alias}
		return sessionsMenu(command, client, "Sessions on "+machine.Alias, "Newest first", false, func(ctx context.Context) ([]machineSession, error) {
			records, err := listStoredTerminalSessionsForTarget(ctx, client, target)
			sessions := make([]machineSession, 0, len(records))
			for _, session := range records {
				sessions = append(sessions, machineSession{target: target, session: session})
			}
			return sessions, err
		})
	case "environment-variables":
		return runEnvironmentVariableScopeTUI(command, client, environmentVariableTarget{machineID: machine.ID, machineName: machine.Alias})
	case "send":
		return actionHomeSendToMachine(command, *machine)
	case "publish":
		return actionPublish(command, machine)
	case "rename":
		name, err := homeDependenciesOf(command.Context()).promptText(prompt.TextOptions{Title: "Rename " + machine.Alias, Initial: machine.Alias, Stdin: os.Stdin, Context: command.Context(), Output: command.ErrOrStderr(), Validate: func(value string) error {
			if strings.TrimSpace(value) == "" {
				return errors.New("enter a name")
			}
			return nil
		}})
		if err != nil {
			return err
		}
		if err = runHomeResult(command, []string{"machine", "rename", machine.ID, name}); err == nil {
			machine.Alias = machinename.Sanitize(name) // the name the server stores
		}
		return err
	case "allow-sleep", "keep-awake":
		err := runHomeResult(command, []string{"machine", "availability", machine.ID, "--mode", action})
		if err == nil {
			machine.Availability.DesiredMode = strings.ReplaceAll(action, "-", "_")
		}
		return err
	}
	return errors.New("unknown machine action")
}

func machineHomeActions(machine api.UserMachine) []selector.Item {
	actions := make([]selector.Item, 0, 6)
	if machine.Capabilities.TerminalHost.Configured && !machine.PolicyOff("terminal") {
		actions = append(actions,
			selector.Item{ID: "terminal", Title: "Open terminal", Description: "Start a new session and attach"},
			selector.Item{ID: "sessions", Title: "Sessions on this machine", Description: "Reattach, rename or close"},
		)
	}
	if machine.Capabilities.FileReceive.Configured && !machine.PolicyOff("files") {
		if sourceMachineID, err := configuredMachineID(); err != nil || sourceMachineID != machine.ID {
			actions = append(actions, selector.Item{ID: "send", Title: "Send files", Description: "Search, drop or paste files to send"})
		}
	}
	if machineSupportsEnvironmentInjection(machine) {
		actions = append(actions, selector.Item{ID: "environment-variables", Title: "Environment variables", Description: "Variables for new processes on this machine"})
	}
	if machine.CanManage && machine.Online {
		actions = append(actions, selector.Item{ID: "publish", Title: "Publish a host or subnet", Description: "Reach something on its network, such as a NAS"})
	}
	if machine.Reach != nil { // seen only to reach its ports, services or exit node: nothing here to manage
		return actions
	}
	// One toggle row: selecting it switches to the other mode.
	if machine.Availability.DesiredMode == "keep_awake" {
		actions = append(actions, selector.Item{ID: "allow-sleep", Title: "Stay awake: on", Description: "Select to let it sleep normally"})
	} else {
		actions = append(actions, selector.Item{ID: "keep-awake", Title: "Stay awake: off", Description: "Select to keep it reachable when idle"})
	}
	return append(actions, selector.Item{ID: "rename", Title: "Rename", Description: "Change the name shown everywhere"})
}

func chooseMachineHomeAction(command *cobra.Command, machine api.UserMachine) (selector.Item, error) {
	subtitle := machineStatusSummary(machine)
	if platform := platformLabel(machine.Platform); platform != "" {
		subtitle += " · " + platform
	}
	return chooseHomeActionIn(command, machine.Alias, subtitle, machineHomeActions(machine))
}

// machineStatusSummary also names what is allowed on a machine someone else manages.
func machineStatusSummary(machine api.UserMachine) string {
	if machine.CanManage {
		return machineAvailabilityLabel(machine)
	}
	allowed := firstNonEmpty(strings.ReplaceAll(strings.Join(machine.Permissions, ", "), "_", " "), "nothing")
	if machine.Reach != nil {
		allowed = machine.Reach.String()
	}
	return machineAvailabilityLabel(machine) + " · you may use: " + allowed
}

func machineAvailabilityLabel(machine api.UserMachine) string {
	if machine.Online {
		return "Online"
	}
	switch strings.ToLower(strings.TrimSpace(machine.State)) {
	case "revoked", "deleted":
		return "Unavailable"
	default:
		return "Offline"
	}
}

// machineListState is the STATE column of the machine lists: an offline machine that is allowed to
// sleep says so, because that is the likely reason it is unreachable.
func machineListState(machine api.UserMachine) string {
	if machine.Online {
		return "online"
	}
	state := machine.State
	if machine.Availability.DesiredMode == "allow_sleep" && machine.Phone == nil && state != "revoked" && state != "deleted" {
		return "offline (allowed to sleep)"
	}
	return state
}

func machineDisplayTitle(machine api.UserMachine, currentMachineID string) string {
	if machine.ID == currentMachineID {
		return machine.Alias + " (this computer)"
	}
	return machine.Alias
}

func droppedFilePaths(value string) ([]string, error) {
	paths, err := splitDroppedPaths(strings.TrimSpace(value))
	if err != nil || len(paths) == 0 {
		return nil, errors.New("drop or paste at least one valid file or folder path")
	}
	for index, path := range paths {
		path = filepath.Clean(path)
		if !filepath.IsAbs(path) {
			absolute, absoluteErr := filepath.Abs(path)
			if absoluteErr != nil {
				return nil, absoluteErr
			}
			path = absolute
		}
		if _, statErr := os.Stat(path); statErr != nil {
			return nil, commandPreparationFailure{step: prepareSelectedFile, cause: statErr}
		}
		paths[index] = path
	}
	return paths, nil
}

func homeLoading(command *cobra.Command, title, detail string, work func(context.Context) error) error {
	return homeDependenciesOf(command.Context()).loading(command, title, detail, work)
}

func defaultHomeLoading(command *cobra.Command, title, detail string, work func(context.Context) error) error {
	return selector.Loading(command.Context(), title, detail, os.Stdin, command.ErrOrStderr(), work)
}

// homeLoad runs one slow read behind the TUI spinner and returns its value.
func homeLoad[T any](command *cobra.Command, title, detail string, work func(context.Context) (T, error)) (T, error) {
	var value T
	err := homeLoading(command, title, detail, func(ctx context.Context) (err error) { value, err = work(ctx); return err })
	return value, err
}
