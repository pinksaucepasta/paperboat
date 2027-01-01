//go:build linux

package appcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/machinechannel"
)

// Sending to computers that are offline, as the console does (console/lib/files.ts sendForLater): the files are uploaded once to
// an online machine of the account, and that machine sends them on as pb send there does, encrypted for each computer, into
// storage or to a machine that keeps them. Its own copy is deleted with the last send.

// laterPoll is the longest pause between two questions how far such a send is (a var so tests can shorten it).
var laterPoll = 5 * time.Second

// laterSend is what the sends of one pick to several computers share.
type laterSend struct {
	turn    chan struct{}   // one of the sends runs at a time; it guards all but open
	files   *transfer       // the upload to carrier; it has the files
	carrier api.UserMachine // the machine that sends them on
	ids     []string        // the files in carrier's Inbox, once they are all there

	mu   sync.Mutex
	open map[*transfer]bool // the sends that may still need the files
}

// drop ends t's need for the files; the last one closes them.
func (l *laterSend) drop(t *transfer) {
	l.mu.Lock()
	last := l.open[t] && len(l.open) == 1
	delete(l.open, t)
	l.mu.Unlock()
	if last {
		l.files.closeFiles()
	}
}

func (l *laterSend) isLast() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.open) == 1
}

// SendFilesLater is SendFiles for computers that are offline, named by a JSON list of ids. It returns {"transferIds"}, one for each.
func (c *Core) SendFilesLater(machineIDsJSON, filesJSON string) (string, error) {
	var machines []string
	_ = json.Unmarshal([]byte(machineIDsJSON), &machines)
	l := &laterSend{turn: make(chan struct{}, 1), files: &transfer{}, open: map[*transfer]bool{}}
	if len(machines) > 0 {
		l.files.machineID = machines[0] // only until the first send chose the carrier
	}
	if err := c.openFiles(l.files, filesJSON); err != nil {
		return "", err
	}
	sends, ids := make([]*transfer, len(machines)), make([]string, len(machines))
	for i, id := range machines {
		sends[i] = &transfer{id: "x_" + uuid.NewString(), machineID: id, name: l.files.name, later: l, arrived: map[string]bool{}}
		ids[i], l.open[sends[i]] = sends[i].id, true
	}
	if err := c.startSends(sends); err != nil {
		return "", err
	}
	out, _ := json.Marshal(map[string][]string{"transferIds": ids})
	return string(out), nil
}

// keeper is what keeps files for a computer that is offline: storage, or a machine; neither when nothing can.
type keeper struct {
	stored     bool
	holder     api.InboxHolder
	notAllowed bool // a machine could, but the policy (hold_files) does not let it
}

// keeperFor asks who keeps files that carrier sends to destination: carrier itself where it may, else the first that can.
func keeperFor(ctx context.Context, client *api.Client, carrier api.UserMachine, destination string) (keeper, error) {
	list, err := withStepTimeout(ctx, func(ctx context.Context) (api.InboxHolders, error) {
		return client.TeamInboxHolders(ctx, carrier.ID, destination)
	})
	k := keeper{stored: list.Stored, notAllowed: list.NotAllowed}
	if i := slices.IndexFunc(list.Holders, func(h api.InboxHolder) bool { return h.MachineID == carrier.ID }); i >= 0 {
		k.holder = list.Holders[i]
	} else if len(list.Holders) > 0 {
		k.holder = list.Holders[0]
	}
	return k, err
}

// filesKeepers says, before a send, what keeps files for the computers machineIds while they are offline. carrierId is
// the machine that sends them, when it already has them; else the online one that would get them from this phone.
func (c *Core) filesKeepers(a arguments) (any, error) {
	raw, _ := a["machineIds"].([]any)
	if len(raw) == 0 || len(raw) > maxTransfers {
		return nil, failure("invalid_request", fmt.Sprintf("Choose 1 to %d machines.", maxTransfers), nil)
	}
	client, ctx, cancel, done, err := c.listClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	s, err := c.currentSession()
	if err != nil {
		return nil, err
	}
	from := a.str("carrierId")
	var machines []api.UserMachine
	if from == "" {
		if machines, err = client.ListUserMachines(ctx); err != nil {
			return nil, apiFailure("Paperboat could not load your machines", err)
		}
	}
	keepers := make([]map[string]any, len(raw))
	var asks errgroup.Group
	asks.SetLimit(8)
	for i, v := range raw {
		id, _ := v.(string)
		keepers[i] = map[string]any{"id": id}
		carrier := api.UserMachine{ID: from}
		if from == "" {
			at := slices.IndexFunc(machines, func(m api.UserMachine) bool { return m.ID == id })
			if at < 0 {
				continue
			}
			if at = carrierFor(machines, machines[at], s.profile.Account.ID, ""); at < 0 {
				continue
			}
			carrier = machines[at]
		}
		asks.Go(func() error {
			k, err := keeperFor(ctx, client, carrier, id)
			keepers[i]["stored"], keepers[i]["holder"], keepers[i]["notAllowed"] = k.stored, k.holder.Name, k.notAllowed
			if k.holder.MachineID != "" {
				keepers[i]["holderId"] = k.holder.MachineID
			}
			return err
		})
	}
	if err := asks.Wait(); err != nil {
		return nil, apiFailure("Paperboat could not ask who can keep the files", err)
	}
	if err := done(); err != nil {
		return nil, err
	}
	return map[string]any{"keepers": keepers}, nil
}

func (c *Core) runLater(ctx context.Context, t *transfer) error {
	l := t.later
	c.transferEvent(t, "preparing", 0, "")
	select {
	case l.turn <- struct{}{}:
	default:
		c.transferEvent(t, "waiting", 0, "Waiting for other sends to finish.")
		select {
		case l.turn <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	defer func() { <-l.turn }()
	s, err := c.currentSession()
	if err != nil {
		return err
	}
	client, err := c.client(s)
	if err != nil {
		return err
	}
	machine, err := withStepTimeout(ctx, func(ctx context.Context) (api.UserMachine, error) { return client.GetUserMachine(ctx, t.machineID) })
	if err != nil {
		return apiFailure("Paperboat could not find this machine", err)
	}
	if err := takesFiles(machine); err != nil {
		return err
	}
	if err := l.chooseCarrier(ctx, client, machine, s.profile.Account.ID); err != nil {
		return err
	}
	var k keeper
	away, back := awayWords(machine)
	if !receivesNow(machine) { // else it is back since it was chosen: the carrier sends to it directly
		if k, err = keeperFor(ctx, client, l.carrier, machine.ID); err != nil {
			return apiFailure("Paperboat could not ask who can keep the files for "+machine.Alias, err)
		}
		switch {
		case k.stored || k.holder.MachineID != "":
		case k.notAllowed:
			return failure("refused", away+", and the team’s policy (hold_files) doesn’t let another machine keep the files. Send when "+back+".", nil)
		default:
			return nobodyKeeps(machine)
		}
	}
	if l.ids == nil {
		l.files.shownAs = t
		if err := c.runTransfer(ctx, l.files); err != nil {
			return err
		}
		if l.ids, err = c.uploadedIDs(ctx, s, l); err != nil {
			return err
		}
	}
	t.mu.Lock()
	t.size = l.files.size
	t.mu.Unlock()
	c.transferEvent(t, "waiting", t.size, l.carrier.Alias+" is sending it.")
	if err := c.sendOn(ctx, s, t, machine.Alias, k.holder.MachineID); err != nil {
		return err
	}
	count, it, arrives := countFiles(len(l.ids)), "it", "It arrives"
	if len(l.ids) != 1 {
		it, arrives = "them", "They arrive"
	}
	t.mu.Lock()
	switch {
	case k.stored:
		t.note = count + " in storage for " + machine.Alias + ". " + arrives + " when " + back + "."
	case k.holder.MachineID != "":
		t.note = k.holder.Name + " has " + count + " for " + machine.Alias + " and sends " + it + " when " + back + ". " + k.holder.Name + " must be on at that time."
	}
	t.mu.Unlock()
	l.drop(t) // before the next one's turn, which deletes the copies when it is the last
	return nil
}

func countFiles(n int) string {
	if n == 1 {
		return "1 file"
	}
	return fmt.Sprintf("%d files", n)
}

// awayWords are what machine, which takes no files now, is, and what it is when they arrive, in the console's words.
func awayWords(m api.UserMachine) (away, back string) {
	if m.Online {
		return "Paperboat is starting on " + m.Alias, m.Alias + " is ready"
	}
	return m.Alias + " is offline", m.Alias + " is back"
}

func nobodyKeeps(m api.UserMachine) error {
	away, back := awayWords(m)
	return failure("offline", away+", and no machine that is on can keep the files. Turn on a machine signed in to pb, or send when "+back+".", nil)
}

// chooseCarrier finds the online machine to upload to. One that has some of the files stays the carrier.
func (l *laterSend) chooseCarrier(ctx context.Context, client *api.Client, destination api.UserMachine, me string) error {
	machines, err := withStepTimeout(ctx, client.ListUserMachines)
	if err != nil {
		return apiFailure("Paperboat could not load your machines", err)
	}
	used := ""
	if l.ids != nil || l.files.committed() > 0 {
		used = l.carrier.ID
	}
	i := carrierFor(machines, destination, me, used)
	if i < 0 && used != "" && (l.carrier.OwnerTeamID == "" || !ownComputer(destination, me)) {
		return failure("offline", l.carrier.Alias+" has the files and is offline. Tap Retry when it is back.", nil)
	}
	if i < 0 {
		return nobodyKeeps(destination)
	}
	if l.carrier.ID != machines[i].ID {
		l.files.newRequest()
	}
	l.carrier, l.files.machineID = machines[i], machines[i].ID
	return nil
}

// uploadedIDs finds the uploaded files in the carrier's Inbox by the names it gave them, never by those they had here: an
// older file can have such a name, and would be sent and deleted.
func (c *Core) uploadedIDs(ctx context.Context, s *session, l *laterSend) ([]string, error) {
	step := "Paperboat could not read the Inbox of " + l.carrier.Alias
	ctx, cancel := context.WithTimeout(ctx, inboxListTimeout)
	defer cancel()
	stream, err := c.openMachineInbox(ctx, s, l.carrier.ID, "list", nil, step)
	if err != nil {
		return nil, err
	}
	defer stream.close()
	listed, err := untilDone(ctx, func() ([]api.MachineInboxFile, error) {
		files, _, err := api.MachineInbox(ctx, stream.http, l.carrier.ID, stream.credentials[0])
		return files, err
	}, nil)
	if err != nil {
		return nil, nativeFailure(s, l.carrier.ID, step, err)
	}
	ids := make([]string, len(l.files.sources))
	for i, source := range l.files.sources {
		if i < len(l.files.paths) {
			path := l.files.paths[i]
			name := path[strings.LastIndexAny(path, `/\`)+1:]
			if at := slices.IndexFunc(listed, func(f api.MachineInboxFile) bool { return f.Name == name }); at >= 0 {
				ids[i] = listed[at].ID
			}
		}
		if ids[i] == "" {
			return nil, failure("not_found", source.Basename+" reached "+l.carrier.Alias+" but isn’t in its Inbox. Send it from there.", nil)
		}
	}
	return ids, nil
}

// sendOn has the carrier send its copies to t's computer and waits for the end. A retry leaves out what arrived.
func (c *Core) sendOn(ctx context.Context, s *session, t *transfer, alias, holder string) error {
	l, from := t.later, t.later.carrier.Alias
	ask := machinechannel.Request{SendID: uuid.NewString(), MachineID: t.machineID, HolderID: holder, Remove: l.isLast()}
	var failed error
	open := slices.DeleteFunc(slices.Clone(l.ids), func(id string) bool { return t.arrived[id] })
	for silent, wait := 0, min(time.Second, laterPoll); len(open) > 0; wait = min(wait+time.Second, laterPoll) {
		rows, err := c.askInboxSends(ctx, s, l.carrier.ID, open, ask, "Paperboat could not send from "+from)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil && !ask.Poll {
			return err
		}
		silent++
		for _, row := range rows {
			switch row.State {
			case "":
				continue // no answer for this one
			case machinechannel.InboxSendSent:
				t.arrived[row.id] = true
			case machinechannel.InboxSendFailed:
				failed = errors.Join(failed, laterFailure(row.Error, from, alias))
			case machinechannel.InboxSendNotSignedIn:
				failed = failure("refused", from+" isn’t signed in to pb as you. Run pb login there, then send again.", nil)
			default:
				silent = 0
				continue
			}
			silent = 0
			open = slices.DeleteFunc(open, func(id string) bool { return id == row.id })
		}
		if len(open) == 0 {
			break
		}
		if silent > 10 {
			return failure("network", "The connection to "+from+" was lost. It may still be sending; look in "+alias+"’s Inbox.", err)
		}
		ask.Poll = true
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
	var first *userError
	if errors.As(failed, &first) {
		return first
	}
	return nil
}

// laterFailure is why the carrier could not send, by pb send's code, in the console's words (inboxSendFailure).
func laterFailure(code, from, to string) error {
	switch code {
	case "holder_unavailable":
		return failure("refused", "The machine chosen to keep the files can’t any more. Tap Retry to choose another.", nil)
	case "receiver_key_missing":
		return failure("refused", to+" has not registered the key that waiting files are encrypted for. It does that when Paperboat starts there. Send again then.", nil)
	case "machine_offline":
		return failure("offline", to+" is offline. Try again when it is back.", nil)
	case "destination_storage_full", "destination_cannot_store":
		return failure("refused", to+" has no room for this file.", nil)
	case "destination_file_system_limit", "file_transfer_limit_exceeded":
		return failure("too_large", "This file is too large to send to "+to+".", nil)
	case "destination_busy":
		return failure("busy", to+" is receiving too many files. Try again in a moment.", nil)
	case machinechannel.ErrorInboxFileNotFound:
		return failure("not_found", "The file is no longer in the Inbox of "+from+". Send it again.", nil)
	}
	return failure("refused", from+" couldn’t send the file. Run pb send there to see why.", nil)
}
