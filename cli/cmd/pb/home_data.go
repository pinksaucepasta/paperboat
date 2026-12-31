package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/preferences"
	"github.com/pinksaucepasta/paperboat/shared/selector"
	"github.com/spf13/cobra"
)

// Rows home lists before the rest is only found by typing.
const (
	homeSessionRows = 3
	homeMachineRows = 8
)

// With this computer's service running, machine status comes from it and Paperboat is asked rarely.
const (
	homeRefreshEvery      = 5 * time.Second
	homeServerEvery       = 15 * time.Second
	homeServerEveryDaemon = time.Minute
)

// homeView is what home knows about the account; homeRows draws it.
type homeView struct {
	loaded         bool
	known          bool  // machines are the running service's, drawn until the first load ends
	err            error // why machines or sessions could not be loaded
	machines       []api.UserMachine
	sessions       []machineSession // running, newest first
	favorites      favoriteSet
	inbox          int // file requests waiting for this account
	currentMachine string
}

// homeData loads the home view once and keeps it while the menus are open, so going back to a menu
// shows its rows at once.
type homeData struct {
	command      *cobra.Command
	filters      url.Values // machine filters of the command that opened the menu
	machinesOnly bool

	mu       sync.Mutex
	view     homeView
	client   *api.Client
	loadedAt time.Time
	running  chan struct{}  // closed when the load in progress ends
	rows     map[string]any // what each list screen showed last
}

type homeDataKey struct{}

// newHomeData starts loading at once. The load works on its own copy of the command: menus replace the
// command's context while it runs.
func newHomeData(command *cobra.Command, filters url.Values, machinesOnly bool) *homeData {
	background := *command
	data := &homeData{command: &background, filters: filters, machinesOnly: machinesOnly}
	data.start(command.Context())
	if !machinesOnly { // the other menus draw their rows once, so they wait for the server's
		data.showKnown(command.Context())
	}
	return data
}

// homeDataFor is the data of the home screen that opened this menu, or its own when a command did.
func homeDataFor(command *cobra.Command) *homeData {
	if data, ok := command.Context().Value(homeDataKey{}).(*homeData); ok {
		return data
	}
	return newHomeData(command, nil, true)
}

func (h *homeData) start(ctx context.Context) <-chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.running == nil {
		done := make(chan struct{})
		h.running = done
		go func() {
			h.load(ctx)
			h.mu.Lock()
			h.running = nil
			h.mu.Unlock()
			close(done)
		}()
	}
	return h.running
}

// homeKnownWait bounds the running service's answer, which takes milliseconds: Home opens without it.
const homeKnownWait = 300 * time.Millisecond

var errServiceOffline = errors.New("this computer's Paperboat service cannot reach Paperboat")

// showKnown draws the machines the running service holds while the first load asks the server.
func (h *homeData) showKnown(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, homeKnownWait)
	defer cancel()
	machines, reachable, ok := knownMachines(ctx)
	if !ok {
		return
	}
	currentMachine, _ := configuredMachineID()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.view.loaded {
		return // the server was faster
	}
	h.view.known, h.view.machines, h.view.currentMachine = true, machines, currentMachine
	if !reachable {
		h.view.err = errServiceOffline
	}
}

func (h *homeData) load(ctx context.Context) {
	h.mu.Lock()
	client := h.client
	h.mu.Unlock()
	if client == nil {
		var err error
		if client, err = homeDependenciesOf(ctx).backend(h.command); err != nil {
			h.mu.Lock()
			h.view.err, h.view.loaded, h.loadedAt = err, true, time.Now()
			h.mu.Unlock()
			return
		}
	}
	var group sync.WaitGroup
	var next homeView
	var machinesErr, sessionsErr, favoritesErr, inboxErr error
	group.Go(func() { next.machines, machinesErr = client.ListUserMachinesFiltered(ctx, h.filters) })
	group.Go(func() { next.favorites, favoritesErr = loadFavorites(ctx, client) })
	if !h.machinesOnly {
		group.Go(func() { next.sessions, sessionsErr = loadRunningSessions(ctx, client) })
		group.Go(func() {
			if account := signedInAccount(h.command).ID; account != "" {
				next.inbox, inboxErr = client.PendingInboxCount(ctx, account)
			}
		})
	}
	next.currentMachine, _ = configuredMachineID()
	group.Wait()
	if ctx.Err() != nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	// A part that failed keeps its last known rows; stars and the inbox count are not worth a warning.
	if machinesErr != nil {
		next.machines = h.view.machines
	}
	if sessionsErr != nil {
		next.sessions = h.view.sessions
	}
	if favoritesErr != nil {
		next.favorites = h.view.favorites
	}
	if inboxErr != nil {
		next.inbox = h.view.inbox
	}
	if next.favorites == nil {
		next.favorites = favoriteSet{}
	}
	next.err = cmp.Or(machinesErr, sessionsErr)
	next.loaded = true
	h.client, h.view, h.loadedAt = client, next, time.Now()
}

// loadRunningSessions reads the caller's running sessions with one list (one request a 200), whatever the number of machines.
func loadRunningSessions(ctx context.Context, client *api.Client) ([]machineSession, error) {
	page, err := client.SharedTerminalSessionsFiltered(ctx, url.Values{"owner": {"mine"}, "state": {"running"}})
	if err != nil {
		return nil, err
	}
	sessions := make([]machineSession, 0, len(page))
	for _, item := range page {
		sessions = append(sessions, catalogSession(item, environmentTarget{kind: environmentUserMachine, id: item.Target.MachineID, name: firstNonEmpty(item.Target.Name, item.Machine)}))
	}
	sortSessionsByActivity(sessions)
	return sessions, nil
}

func (h *homeData) snapshot() homeView {
	h.mu.Lock()
	defer h.mu.Unlock()
	view := h.view
	view.machines, view.sessions = slices.Clone(view.machines), slices.Clone(view.sessions)
	return view
}

// expire makes the next menu reload: something that ran may have changed what is listed.
func (h *homeData) expire() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.loadedAt = time.Time{}
}

// reset also drops the sign-in: Settings may have changed the account, server or workspace.
func (h *homeData) reset() {
	h.expire()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.client, h.view, h.rows = nil, homeView{}, nil
}

func (h *homeData) age() time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	return time.Since(h.loadedAt)
}

// refresh brings the view up to date. It reports a failure only when older rows stay on screen;
// without any, the rows themselves say what is wrong.
func (h *homeData) refresh(ctx context.Context) error {
	if view := h.snapshot(); !view.loaded && view.err != nil {
		return view.err // the service already knows: say the rows are old now, not when the request gives up
	}
	limit := homeServerEvery
	if h.statusFromDaemon(ctx) {
		limit = homeServerEveryDaemon
	}
	if h.age() >= limit {
		select {
		case <-h.start(h.command.Context()):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	view := h.snapshot()
	if _, shown := homeProblemRow(view); shown {
		return nil
	}
	return view.err
}

// wait returns the view once the first load is done.
func (h *homeData) wait(ctx context.Context) (homeView, error) {
	for {
		h.mu.Lock()
		loaded, running := h.view.loaded, h.running
		h.mu.Unlock()
		if loaded {
			view := h.snapshot()
			if view.err != nil && len(view.machines) == 0 {
				return view, view.err
			}
			return view, nil
		}
		if running == nil {
			if err := ctx.Err(); err != nil {
				return homeView{}, err
			}
			h.start(h.command.Context())
			continue
		}
		select {
		case <-running:
		case <-ctx.Done():
			return homeView{}, ctx.Err()
		}
	}
}

// statusFromDaemon takes which machines are online from this computer's service. It answers in
// milliseconds and costs Paperboat nothing; it reports false when the service cannot tell.
func (h *homeData) statusFromDaemon(ctx context.Context) bool {
	h.mu.Lock()
	loaded := h.view.loaded
	h.mu.Unlock()
	if !loaded {
		return false
	}
	snapshot, err := hostDependenciesOf(ctx).warmSnapshot(ctx)
	if err != nil || len(snapshot.Health) > 0 {
		return false
	}
	known, ok := workspaceSnapshotMachines(ctx, snapshot.Machines)
	if !ok {
		return false
	}
	ready := make(map[string]bool, len(known))
	for _, machine := range known {
		ready[machine.ID] = machine.RuntimeState == "ready"
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for index := range h.view.machines {
		if online, listed := ready[h.view.machines[index].ID]; listed {
			h.view.machines[index].Online = online
		}
	}
	return true
}

// togglePin stars or unstars a machine or session, here and on the account.
func (h *homeData) togglePin(command *cobra.Command, kind, id string) error {
	h.mu.Lock()
	client, pinned := h.client, h.view.favorites.IsFavorite(kind, id)
	h.mu.Unlock()
	if client == nil {
		return nil
	}
	if err := homeLoading(command, "Pin", "Saving", func(ctx context.Context) error { return setFavorite(ctx, client, kind, id, !pinned) }); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.view.favorites.Set(kind, id, !pinned)
	return nil
}

func (h *homeData) backend() (*api.Client, error) {
	h.mu.Lock()
	client := h.client
	h.mu.Unlock()
	if client != nil {
		return client, nil
	}
	return homeDependenciesOf(h.command.Context()).backend(h.command)
}

func (v homeView) machine(id string) (api.UserMachine, bool) {
	index := slices.IndexFunc(v.machines, func(machine api.UserMachine) bool { return machine.ID == id })
	if index < 0 {
		return api.UserMachine{}, false
	}
	return v.machines[index], true
}

func (v homeView) session(id string) (machineSession, bool) {
	index := slices.IndexFunc(v.sessions, func(session machineSession) bool { return machineSessionFavoriteID(session) == id })
	if index < 0 {
		return machineSession{}, false
	}
	return v.sessions[index], true
}

// homeRows is the home menu: pinned shortcuts, running sessions, machines, then everything else, in the
// order and with the rows the person chose in Settings.
func homeRows(ctx context.Context, view homeView) []selector.Item {
	doc := preferences.FromContext(ctx)
	var rows []selector.Item
	row, needed := homeProblemRow(view)
	if needed {
		rows = append(rows, row)
	}
	if row.ID == "login" { // everything else needs an account
		return append(rows, slices.DeleteFunc(personalizedHomeItems(doc), func(item selector.Item) bool { return item.ID != "doctor" && item.ID != "settings" })...)
	}
	for _, item := range personalizedHomeItems(doc) {
		switch item.ID {
		case "sessions":
			rows = append(rows, homeSessionItems(ctx, view)...)
		case "machines":
			rows = append(rows, homeMachineItems(ctx, view)...)
		case "inbox":
			if view.inbox > 0 {
				item.Title = fmt.Sprintf("Team Inbox (%d)", view.inbox)
			}
			rows = append(rows, item)
		default:
			rows = append(rows, item)
		}
	}
	return rows
}

// homeProblemRow is the first row when the account cannot be shown: what is wrong and the way out of it.
func homeProblemRow(view homeView) (selector.Item, bool) {
	switch {
	case view.err == nil:
		return selector.Item{}, false
	case errors.Is(view.err, config.ErrNoCredentials) || errors.Is(view.err, config.ErrSecretNotFound) || errors.Is(view.err, api.ErrUnauthenticated):
		return selector.Item{ID: "login", Title: "Sign in", Description: "Approve this computer in your browser", Action: true}, true
	case len(view.machines) > 0:
		return selector.Item{}, false // the last known rows stay, and the menu says so
	}
	return selector.Item{ID: "retry", Title: "Try again", Description: userFacingError(view.err), Action: true}, true
}

func homeSessionItems(ctx context.Context, view homeView) []selector.Item {
	sessions := slices.Clone(view.sessions)
	reachable := func(entry machineSession) bool {
		machine, listed := view.machine(entry.target.id)
		return listed && machine.Online
	}
	slices.SortStableFunc(sessions, func(a, b machineSession) int {
		if order := compareFavorites(reachable(a), reachable(b)); order != 0 {
			return order
		}
		return compareFavorites(view.favorites.IsFavorite("session", machineSessionFavoriteID(a)), view.favorites.IsFavorite("session", machineSessionFavoriteID(b)))
	})
	items := make([]selector.Item, 0, len(sessions))
	for index, entry := range sessions {
		id := machineSessionFavoriteID(entry)
		details := []string{entry.target.name}
		if activity := sessionActivityLabel(entry.session); activity != "—" {
			details = append(details, activity)
		}
		if reachable(entry) {
			details = append(details, relativeTimestamp(entry.activity()))
		} else {
			details = append(details, "machine offline")
		}
		items = append(items, selector.Item{
			ID: "session:" + id, Group: "Running sessions", Title: entry.session.Name, Description: strings.Join(details, " · "),
			Search: "session resume attach " + sessionIdentificationSearch(entry.session), Favorite: view.favorites.IsFavorite("session", id), Hidden: index >= homeSessionRows,
		})
	}
	return items
}

func homeMachineItems(ctx context.Context, view homeView) []selector.Item {
	const group = "Machines"
	if !view.loaded && !view.known {
		return []selector.Item{{ID: "loading", Group: group, Title: "Loading machines…"}}
	}
	items := machineItems(ctx, view)
	for index := range items {
		items[index].Group, items[index].Hidden = group, index >= homeMachineRows
	}
	if len(items) > homeMachineRows {
		items = append(items, selector.Item{ID: "machines", Group: group, Title: fmt.Sprintf("All %d machines", len(items)), Action: true})
	}
	if view.err != nil && len(items) == 0 {
		return nil // the problem row says why
	}
	if view.currentMachine == "" {
		setup := setupItem
		setup.Group = group
		items = append(items, setup)
	}
	add := addMachineItem
	add.Group = group
	return append(items, add)
}

var (
	setupItem      = selector.Item{ID: "setup", Title: "Set up this computer", Description: "Reach it from your other machines and share its ports", Action: true}
	addMachineItem = selector.Item{ID: "add-machine", Title: "+ Add machine", Description: "Connect another computer", Search: "new pair enroll", Action: true}
)

// machineItems lists machines: pinned, online, by name; this computer last.
func machineItems(ctx context.Context, view homeView) []selector.Item {
	machines := slices.Clone(view.machines)
	sortMachinesForDisplay(machines, view.favorites, view.currentMachine)
	items := make([]selector.Item, 0, len(machines))
	for _, machine := range machines {
		items = append(items, selector.Item{
			ID: "machine:" + machine.ID, Title: machineDisplayTitle(machine, view.currentMachine),
			Description: preferenceDetails(ctx, "machines", map[string]string{"status": machineAvailabilityLabel(machine), "platform": machineSystemLabel(machine), "id": machine.ID}),
			Search:      "machine connect terminal " + machine.ID + " " + machine.WorkspaceRoot, Favorite: view.favorites.IsFavorite("machine", machine.ID),
		})
	}
	return items
}

func platformLabel(platform string) string {
	switch platform {
	case "darwin":
		return "macOS"
	case "linux":
		return "Linux"
	case "windows":
		return "Windows"
	case "android":
		return "Android"
	}
	return platform
}

func machineSystemLabel(machine api.UserMachine) string {
	if machine.Phone != nil {
		return "App"
	}
	return platformLabel(machine.Platform)
}

func sortMachinesForDisplay(machines []api.UserMachine, favorites favoriteSet, currentMachineID string) {
	slices.SortStableFunc(machines, func(a, b api.UserMachine) int {
		return cmp.Or(
			-compareFavorites(a.ID == currentMachineID, b.ID == currentMachineID), // this computer last
			compareFavorites(favorites.IsFavorite("machine", a.ID), favorites.IsFavorite("machine", b.ID)),
			compareFavorites(a.Online, b.Online),
			strings.Compare(strings.ToLower(a.Alias), strings.ToLower(b.Alias)),
		)
	})
}

// homeTypedRows offers to share a port as soon as one is typed.
func homeTypedRows(value string) []selector.Item {
	value = strings.TrimSpace(value)
	port, err := strconv.ParseUint(value, 10, 16)
	if err != nil || port < 10 {
		return nil
	}
	return []selector.Item{{ID: "share:" + value, Title: "Share port " + value, Description: "Makes a private link and copies it", Action: true}}
}

// signedInAccount is the account saved with this computer's sign-in; it needs no request.
func signedInAccount(command *cobra.Command) config.Account {
	cfg, err := config.Load(configPathFlag(command))
	if err != nil {
		return config.Account{}
	}
	if server, _ := command.Flags().GetString("server"); strings.TrimSpace(server) != "" {
		if cfg.ServerURL, err = config.NormalizeServerURL(server); err != nil {
			return config.Account{}
		}
	}
	return savedAccount(cfg)
}

func savedAccount(cfg *config.Config) config.Account {
	if cfg.ServerURL == "" {
		return config.Account{}
	}
	store, err := config.ProfileStoreFor(cfg)
	if err != nil {
		return config.Account{}
	}
	profile, err := store.Load(cfg.ServerURL)
	if err != nil {
		return config.Account{}
	}
	return profile.Account
}
