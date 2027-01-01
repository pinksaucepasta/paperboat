//go:build linux

package appcore

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// Sending to another phone of the account. A phone never listens, so the files wait on one of the account's own
// machines until Paperboat is open on that phone: the same delivery `pb send --to <app>` (cli/cmd/pb/send_app.go) and
// the console make, and the other phone collects it as any other (inbox_receive.go).

// phonesList is the account's other phones signed in with the app.
func (c *Core) phonesList(arguments) (any, error) {
	s, err := c.currentSession()
	if err != nil {
		return nil, err
	}
	client, ctx, cancel, done, err := c.listClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	machines, err := client.ListPhones(ctx, "")
	if err != nil {
		return nil, apiFailure("Paperboat could not load your app machines", err)
	}
	if err := done(); err != nil {
		return nil, err
	}
	phones := []map[string]any{}
	for _, phone := range machines {
		if phone.ID == s.profile.MachineID {
			continue
		}
		row := map[string]any{"id": phone.ID, "name": phone.Alias, "online": phone.Online, "tags": phone.Tags, "deviceType": phone.DeviceType}
		if phone.LastSeenAt != nil {
			row["lastSeenAt"] = phone.LastSeenAt.UTC().Format(time.RFC3339)
		}
		phones = append(phones, row)
	}
	return map[string]any{"phones": phones}, nil
}

// SendFilesToPhone is SendFiles for another phone of the account, named by its id in phones.list.
func (c *Core) SendFilesToPhone(appID, filesJSON string) (string, error) {
	return c.sendFiles(&transfer{appID: appID}, filesJSON)
}

// canHold says a machine can keep files for a phone now: one the account owns (the server refuses a team's), online and
// receiving files. Own means not team-owned and not another account's (sharedWithYou): the account's own machine
// shared into a team can hold, as the console's carriers decide (owner_account is its account).
func canHold(m api.UserMachine, me string) bool {
	return ownComputer(m, me) && m.Online && m.State == "online" &&
		m.Capabilities.FileReceive.Configured && m.Capabilities.FileReceive.Observed && !m.PolicyOff("files")
}

// carrierFor finds a machine of machines that can take files here and send them on in the account's name: one of its own,
// else a team's that the account manages, whose Inbox it may read. The server lets a team's machine keep nothing for
// the account's own computer. used, when set, is the only one that will do.
func carrierFor(machines []api.UserMachine, destination api.UserMachine, me, used string) int {
	i := slices.IndexFunc(machines, func(m api.UserMachine) bool { return canHold(m, me) && (used == "" || m.ID == used) })
	if i < 0 && !ownComputer(destination, me) {
		i = slices.IndexFunc(machines, func(m api.UserMachine) bool {
			return m.OwnerTeamID != "" && m.CanManage && receivesNow(m) && !m.PolicyOff("files") && (used == "" || m.ID == used)
		})
	}
	return i
}

func ownComputer(m api.UserMachine, me string) bool {
	return m.OwnerTeamID == "" && !sharedWithYou(m, me)
}

func (c *Core) runPhoneTransfer(ctx context.Context, t *transfer) error {
	c.transferEvent(t, "preparing", 0, "")
	if err := c.takePlace(ctx, t); err != nil {
		return err
	}
	defer func() { t.leave() }()
	s, err := c.currentSession()
	if err != nil {
		return err
	}
	client, err := c.client(s)
	if err != nil {
		return err
	}
	phone, err := withStepTimeout(ctx, func(ctx context.Context) (api.UserMachine, error) { return client.GetUserMachine(ctx, t.appID) })
	if err != nil {
		return apiFailure("Paperboat could not find that app machine", err)
	}
	machines, err := withStepTimeout(ctx, client.ListUserMachines)
	if err != nil {
		return apiFailure("Paperboat could not load your machines", err)
	}
	// Bytes already on a machine are resumed there; before that any machine that can hold them will do.
	i := slices.IndexFunc(machines, func(m api.UserMachine) bool { return m.ID == t.holder })
	if i < 0 || t.committed() == 0 {
		i = slices.IndexFunc(machines, func(m api.UserMachine) bool { return canHold(m, s.profile.Account.ID) })
	}
	if i < 0 {
		return failure("offline", "Files for "+phone.Alias+" wait on one of your machines, and none is online. Bring one online, then tap Retry.", nil)
	}
	holder := machines[i]
	if t.holder != holder.ID {
		t.mu.Lock()
		t.holder, t.sent = holder.ID, map[string]int64{}
		t.mu.Unlock()
	}
	if err := t.hash("linux"); err != nil { // the phone keeps them in Android's storage: Linux naming rules
		return err
	}
	mode, err := withStepTimeout(ctx, client.FileTransferMode)
	if err != nil {
		return apiFailure("Paperboat could not read your transfer mode", err)
	}
	source := s.profile.MachineID
	describe := func(ctx context.Context) (api.AppDeliveryGrant, error) {
		client, err := c.client(s)
		if err != nil {
			return api.AppDeliveryGrant{}, err
		}
		return client.AppSendDescriptor(ctx, t.appID, holder.ID, t.batchID, len(t.sources), api.TransferDeclaration{Mode: mode, Bytes: t.size})
	}
	to := sendTarget{machine: holder, name: phone.Alias, source: source, destination: t.appID, mode: mode}
	var grant api.AppDeliveryGrant
	err = c.whileOffline(ctx, t, holder.Alias, true, func() (err error) {
		grant, err = withStepTimeout(ctx, describe)
		return err
	})
	if err != nil {
		return to.failure(err)
	}
	to.first, to.sessionID = &grant.Descriptor, grant.DeliveryID
	to.describe = func(ctx context.Context) (api.FileTransfer, error) {
		fresh, err := describe(ctx)
		if err == nil && fresh.DeliveryID != grant.DeliveryID {
			err = errors.New("the server moved the delivery")
		}
		return fresh.Descriptor, err
	}
	if err := c.upload(ctx, s, t, to); err != nil {
		return err
	}
	// The machine has every file now: they wait there for the phone, open or not. Without this they last minutes.
	if client, err = c.client(s); err != nil {
		return err
	}
	if _, err := withStepTimeout(ctx, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, client.HoldAppDelivery(ctx, t.appID, grant.DeliveryID)
	}); err != nil {
		return to.failure(err)
	}
	if !phone.Online {
		t.mu.Lock()
		t.note = "Waiting on " + holder.Alias + ". Open Paperboat on " + phone.Alias + " to receive; " + holder.Alias + " must be online then."
		t.mu.Unlock()
	}
	return nil
}
