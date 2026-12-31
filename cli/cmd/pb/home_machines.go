package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/machinename"
	"github.com/pinksaucepasta/paperboat/shared/prompt"
	"github.com/pinksaucepasta/paperboat/shared/selector"
	"github.com/spf13/cobra"
)

// actionHomeMachines is the menu of every machine, as `pb machine` opens it.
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
			view := home.snapshot()
			items := machineItems(ctx, view)
			if view.currentMachine == "" {
				items = append(items, setupItem)
			}
			return append(items, addMachineItem)
		}
		subtitle := ""
		if len(view.machines) == 0 {
			subtitle = "No machines yet. Add this or another computer."
		}
		if items := rows(); len(items) == 1 {
			return runHomeSelection(command, home, selector.Result{Item: items[0]})
		}
		selection, err := homeDependenciesOf(ctx).menu(selector.Options{
			Context: ctx, Stdin: os.Stdin, Output: command.ErrOrStderr(), Title: "Machines", Subtitle: subtitle, Items: rows(), Selected: selected, Select: "open",
			Refresh: func(refreshCtx context.Context) ([]selector.Item, error) {
				err := home.refresh(refreshCtx)
				return rows(), err
			},
			RefreshEvery: homeRefreshEvery, RefreshNow: true,
			Keys: []selector.Key{{Key: "ctrl+t", Action: "send", Desc: "send files"}, {Key: "ctrl+f", Action: "pin", Desc: "pin", Row: true}, {Key: "ctrl+r", Action: "refresh", Desc: "refresh"}},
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
	choice, _, err := pickIn(command, selector.Options{Title: title, Items: machineItems(command.Context(), view), Empty: "No machine is online with its terminal on. See pb ls, or add one with pb machine add.", Select: "connect"})
	return strings.TrimPrefix(choice.ID, "machine:"), err
}

// waitForHome shows the loading page only while the first load runs. Trying again after a failure asks again.
func waitForHome(command *cobra.Command, home *homeData, title string) (homeView, error) {
	failed := false
	return homeLoad(command, title, "Loading your machines", func(ctx context.Context) (homeView, error) {
		if failed {
			home.reset()
		}
		view, err := home.wait(ctx)
		failed = err != nil
		return view, err
	})
}

// openMachine opens a machine's menu; a terminal is its first row.
func openMachine(command *cobra.Command, home *homeData, machine api.UserMachine) error {
	defer home.expire()
	client, err := home.backend()
	if err != nil {
		return err
	}
	return machineMenu(command, client, machine)
}

// actionHomeAddMachine shows the commands that add a machine; Enter copies one. The machine is in the list once it joined.
func actionHomeAddMachine(command *cobra.Command) error {
	var result struct {
		Data struct {
			ExpiresAt time.Time `json:"expires_at"`
			Posix     string    `json:"linux_macos_command"`
			Windows   string    `json:"windows_command"`
		} `json:"data"`
	}
	if err := homeLoading(command, "Add machine", "Getting the command", func(ctx context.Context) error {
		output := &homeOutput{}
		if err := runHomeChild(ctx, command, []string{"machine", "add", "--json"}, strings.NewReader(""), output, io.Discard); err != nil {
			return err
		}
		return json.Unmarshal([]byte(output.String()), &result)
	}); err != nil {
		return err
	}
	added, selected := result.Data, ""
	for {
		choice, err := chooseIn(command, selector.Options{
			Title: "Add machine", Subtitle: "Run the command on the other computer. It works until " + added.ExpiresAt.Local().Format("15:04") + ".", Select: "copy", Selected: selected,
			Items: []selector.Item{
				{ID: added.Posix, Title: "Copy for Linux or macOS", Description: added.Posix},
				{ID: added.Windows, Title: "Copy for Windows PowerShell", Description: added.Windows},
			},
		})
		if err != nil {
			return err
		}
		selected = choice.ID
		copyNamed(command, "Command", choice.ID)
	}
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

// sessionRows is what the sessions screen lists.
type sessionRows struct {
	own       []machineSession
	shared    []api.SharedTerminalSession // what teammates share with this account
	favorites favoriteSet
}

const sharedSessionPrefix = "shared:"

// sessionsMenu lists sessions from one source: Enter goes back to a session, Tab opens its actions.
func sessionsMenu(command *cobra.Command, client *api.Client, title, subtitle string, withShared bool, load func(context.Context) ([]machineSession, error)) error {
	return listScreen[sessionRows]{
		id: "sessions/" + title, title: title, detail: "Loading sessions", every: homeServerEvery,
		load: func(ctx context.Context) (rows sessionRows, err error) {
			var group sync.WaitGroup
			var favoritesErr, sharedErr, emailErr error
			var byEmail []api.SharedTerminalSession
			group.Go(func() { rows.favorites, favoritesErr = loadFavorites(ctx, client) })
			if withShared {
				group.Go(func() {
					rows.shared, sharedErr = client.SharedTerminalSessionsFiltered(ctx, url.Values{"owner": {"shared"}, "live": {"false"}})
				})
				group.Go(func() { byEmail, emailErr = sharedByEmail(ctx, client, url.Values{"live": {"false"}}) })
			}
			rows.own, err = load(ctx)
			group.Wait()
			for _, session := range byEmail {
				if !slices.ContainsFunc(rows.shared, func(s api.SharedTerminalSession) bool { return s.ID == session.ID }) {
					rows.shared = append(rows.shared, session)
				}
			}
			if emailErr != nil && ctx.Err() == nil {
				selector.SetNotice(sharedByEmailMissing)
			}
			return rows, cmp.Or(err, sharedErr, favoritesErr)
		},
		menu: func(rows sessionRows) selector.Options {
			return selector.Options{
				Title: title, Subtitle: subtitle, Items: sessionItems(command.Context(), rows), Select: "resume",
				Empty: "No sessions yet. Open a terminal on a machine to start one.",
				Keys:  []selector.Key{{Key: "tab", Action: "actions", Desc: "actions", Row: true}, {Key: "ctrl+f", Action: "pin", Desc: "pin", Row: true}, {Key: "ctrl+r", Action: "refresh", Desc: "refresh"}},
			}
		},
		act: func(rows sessionRows, selection selector.Result) error {
			return runSessionSelection(command, client, rows, selection)
		},
	}.run(command)
}

// sessionItems lists the caller's sessions, running and pinned ones first, then the ones teammates share.
func sessionItems(ctx context.Context, rows sessionRows) []selector.Item {
	sessions := slices.Clone(rows.own)
	slices.SortStableFunc(sessions, func(a, b machineSession) int {
		return cmp.Or(compareFavorites(a.session.State == "running", b.session.State == "running"),
			compareFavorites(rows.favorites.IsFavorite("session", machineSessionFavoriteID(a)), rows.favorites.IsFavorite("session", machineSessionFavoriteID(b))))
	})
	items := make([]selector.Item, 0, len(sessions)+len(rows.shared))
	for _, entry := range sessions {
		item := machineSessionIdentificationItem(ctx, entry, rows.favorites)
		if len(rows.shared) > 0 {
			item.Group = "Yours"
		}
		items = append(items, item)
	}
	for _, session := range rows.shared {
		items = append(items, selector.Item{ID: sharedSessionPrefix + session.ID, Group: "Shared with you", Title: session.Name, Description: facts(session.Target.Name, session.Role, session.Sharing.Audience), Search: "shared teammates"})
	}
	return items
}

func runSessionSelection(command *cobra.Command, client *api.Client, rows sessionRows, selection selector.Result) error {
	if id, shared := strings.CutPrefix(selection.Item.ID, sharedSessionPrefix); shared {
		if selection.Action == "pin" {
			selector.SetNotice("Only your own sessions can be pinned.")
			return selector.ErrCanceled
		}
		return sharedSessionMenu(command, id, selection.Item.Title)
	}
	index := slices.IndexFunc(rows.own, func(entry machineSession) bool { return machineSessionFavoriteID(entry) == selection.Item.ID })
	if index < 0 {
		return selector.ErrCanceled
	}
	entry := rows.own[index]
	id := machineSessionFavoriteID(entry)
	switch {
	case selection.Action == "pin":
		return homeLoading(command, "Pin", "Saving", func(ctx context.Context) error {
			return setFavorite(ctx, client, "session", id, !rows.favorites.IsFavorite("session", id))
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
// catalog request: one request per machine took tens of seconds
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
	catalog, err := client.SharedTerminalSessionsFiltered(ctx, url.Values{"owner": {"mine"}})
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
		ID: item.ID, Name: item.Name, Machine: item.Machine, StartedIn: item.StartedIn,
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

func machineSessionFavoriteID(entry machineSession) string {
	return entry.target.id + ":" + entry.session.ID
}

// machineMenu is everything one machine can do.
func machineMenu(command *cobra.Command, client *api.Client, machine api.UserMachine) error {
	for {
		action, only, err := chooseMachineHomeAction(command, machine)
		if errors.Is(err, selector.ErrCanceled) {
			return nil
		}
		if err != nil {
			return err
		}
		err = runMachineAction(command, client, &machine, action.ID)
		if only {
			return err
		}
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
	case namePortRow:
		return actionNamePort(command, machine)
	case "front-desk":
		return actionFrontDesk(command, client, *machine)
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
	if machine.CanManage {
		actions = append(actions, selector.Item{ID: namePortRow, Title: "Name a port", Description: "An app on it gets its own address"})
	}
	if machine.CanManage && machine.Online {
		actions = append(actions, selector.Item{ID: "publish", Title: "Publish a host or subnet", Description: "Reach something on its network, such as a NAS"})
	}
	if !machine.CanMaintain {
		return actions
	}
	// One toggle row: selecting it switches to the other mode.
	if machine.Availability.DesiredMode == "keep_awake" {
		actions = append(actions, selector.Item{ID: "allow-sleep", Title: "Stay awake: on", Description: "Select to let it sleep normally"})
	} else {
		actions = append(actions, selector.Item{ID: "keep-awake", Title: "Stay awake: off", Description: "Select to keep it reachable when idle"})
	}
	return append(actions,
		selector.Item{ID: "front-desk", Title: "Front desk", Description: "Where addresses go that match no service"},
		selector.Item{ID: "rename", Title: "Rename", Description: "Change the name shown everywhere"})
}

func chooseMachineHomeAction(command *cobra.Command, machine api.UserMachine) (item selector.Item, only bool, err error) {
	subtitle := machineStatusSummary(machine)
	if platform := machineSystemLabel(machine); platform != "" {
		subtitle += " · " + platform
	}
	empty := "You may not use anything on this machine yet. Ask its owner for access."
	if machine.Reach != nil {
		empty = "No terminal or files are shared with you here; the line above says what is."
	}
	return pickIn(command, selector.Options{Title: machine.Alias, Subtitle: subtitle, Items: machineHomeActions(machine), Empty: empty})
}

// machineStatusSummary also names what is allowed on a machine someone else manages.
func machineStatusSummary(machine api.UserMachine) string {
	if machine.CanManage {
		return machineAvailabilityLabel(machine)
	}
	return machineAvailabilityLabel(machine) + " · you may use: " + machineAccessLabel(machine, false)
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

// machineListState is the STATE column of the machine lists.
func machineListState(machine api.UserMachine) string {
	if machine.Online {
		return "online"
	}
	return machine.State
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

// homeLoad runs one read behind the loading page and returns its value. When it fails the page says why and offers to
// try again, so only use it for work that may run twice.
func homeLoad[T any](command *cobra.Command, title, detail string, work func(context.Context) (T, error)) (T, error) {
	for {
		var value T
		err := homeLoading(command, title, detail, func(ctx context.Context) (err error) { value, err = work(ctx); return err })
		if err == nil || command.Context().Err() != nil || interactiveCanceled(err) || errors.Is(err, selector.ErrInterrupted) {
			return value, err
		}
		if err := homeDependenciesOf(command.Context()).loadFailed(command, title, err); err != nil {
			return value, err
		}
	}
}

// defaultLoadFailed gives the error back when no screen is open: the command then ends with it.
func defaultLoadFailed(command *cobra.Command, title string, err error) error {
	if !selector.ScreenActive() {
		return err
	}
	observeHomeFailure(command, err)
	return selector.LoadFailed(command.Context(), title, homeFailureMessage(command, err), os.Stdin, command.ErrOrStderr())
}
