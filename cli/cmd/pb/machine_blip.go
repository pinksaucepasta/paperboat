package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

func machineOfflineError(err error) bool {
	var remote *api.APIError
	return errors.As(err, &remote) && remote.Code == "machine_offline"
}

// offlineMachineError is what every command says about a machine that is offline (pb daemon stop, powered off).
func offlineMachineError(alias string) error {
	return fmt.Errorf("%s is offline; start Paperboat on it (`pb daemon start`) or repair it (`pb doctor`), then retry", alias)
}

// forSessionMachine names the machine that hosts a terminal session on a machine_offline refusal about it: the server's
// answer carries no name. The refusal comes back unnamed when the session cannot be read.
func forSessionMachine(ctx context.Context, client *api.Client, sessionID string, err error) error {
	if !machineOfflineError(err) {
		return err
	}
	session, lookupErr := client.TerminalSharing(ctx, sessionID)
	if lookupErr != nil {
		return err
	}
	return api.ForMachine(err, session.Target.Name)
}

// forTransferMachine names the machine a file transfer was refused for: the destination, or the session's own machine
// when the server says the session host is the one offline.
func forTransferMachine(ctx context.Context, client *api.Client, sessionID, destination string, err error) error {
	var refusal *api.APIError
	if sessionID != "" && errors.As(err, &refusal) && strings.HasPrefix(refusal.ServerMessage, "Session host") {
		return forSessionMachine(ctx, client, sessionID, err)
	}
	return api.ForMachine(err, destination)
}

// retryWhileMachineOffline runs call again while it answers machine_offline, for at most the context's machine-blip grace.
func retryWhileMachineOffline[T any](ctx context.Context, call func() (T, error)) (T, error) {
	return retryWhile(ctx, timingsOf(ctx).machineBlipGrace, machineOfflineError, call)
}

// longOffline is how long a machine is silent before it is offline and not only changing over (a restart, an update):
// well past the server's own wait for a missed report.
const longOffline = 2 * time.Minute

func offlineForLong(machine api.UserMachine) bool {
	return !machine.Online && machine.LastSeenAt != nil && serverclock.Now().Sub(*machine.LastSeenAt) >= longOffline
}

// sureOffline is ctx without the wait for a machine to come back, when machine has been offline for long: the answer
// is then given at once instead of asking about it for 15 s.
func sureOffline(ctx context.Context, machine api.UserMachine) context.Context {
	if !offlineForLong(machine) {
		return ctx
	}
	return withTimings(ctx, func(timings *commandTimings) { timings.machineBlipGrace = 0 })
}

// retryWhile runs call again while retryable says its error is a handover blip, until grace ends or ctx is done; the
// last result is returned either way.
func retryWhile[T any](ctx context.Context, grace time.Duration, retryable func(error) bool, call func() (T, error)) (T, error) {
	interval := timingsOf(ctx).machineBlipInterval
	deadline := time.Now().Add(grace)
	for {
		value, err := call()
		if err == nil || !retryable(err) || !time.Now().Add(interval).Before(deadline) {
			return value, err
		}
		timer := time.NewTimer(interval)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return value, err
		}
	}
}

// waitForMachineOnline reads the machine again while the server calls it offline, for at most the context's grace, and
// returns it once it is online; a machine that stays offline ends with the machine_offline error.
func waitForMachineOnline(ctx context.Context, resolve func() (api.UserMachine, error)) (api.UserMachine, error) {
	return retryWhileMachineOffline(ctx, func() (api.UserMachine, error) {
		machine, err := resolve()
		if err == nil && !machine.Online {
			err = &api.APIError{Code: "machine_offline", Machine: machine.Alias}
		}
		return machine, err
	})
}
