package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/originhealth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	servepkg "github.com/pinksaucepasta/paperboat/cli/internal/serve"
	"github.com/spf13/cobra"
)

// previewCobraCommandV1 is the only public temporary tunnel command tree.
func previewCobraCommandV1() *cobra.Command {
	command := &cobra.Command{
		Use:           "preview <port|url|path>",
		Short:         "Share a local app with a tunnel that ends by itself",
		Args:          commandArgs(previewTargetArgs),
		RunE:          runPreviewCobra,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	addLinkFlags(command)
	command.Flags().Bool("background", false, "hand it to this computer's background service and return once ready (runs until stopped, --ttl, or the computer restarts; pb tunnel create makes one that stays)")
	command.Flags().Bool("json", false, "print the tunnel as JSON")

	list := &cobra.Command{
		Use:           "list",
		Short:         "List tunnels that end by themselves",
		Args:          commandArgs(cobra.NoArgs),
		RunE:          runPreviewListCobra,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	list.Flags().Bool("json", false, "print the tunnels as JSON")
	tunnelPageFlag(list)
	inventoryFilterFlags(list)
	previewAllFlag(list)

	stop := &cobra.Command{
		Use:           "stop <tunnel>",
		Short:         "Stop a temporary tunnel",
		Args:          commandArgs(cobra.ExactArgs(1)),
		RunE:          runPreviewStopCobra,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	stop.Flags().Bool("json", false, "print the stopped tunnel as JSON")
	status := &cobra.Command{Use: "status <tunnel>", Short: "Show a temporary tunnel's status", Args: commandArgs(cobra.ExactArgs(1)), RunE: runPreviewStatusCobra, SilenceUsage: true, SilenceErrors: true}
	status.Flags().Bool("json", false, "print the tunnel as JSON")
	deleteCommand := &cobra.Command{Use: "delete <tunnel>", Short: "Delete a temporary tunnel", Args: commandArgs(cobra.ExactArgs(1)), RunE: runPreviewStopCobra, SilenceUsage: true, SilenceErrors: true}
	deleteCommand.Flags().Bool("json", false, "print the deleted tunnel as JSON")
	// Inspector views and deliberate replay share the exact tunnel implementation.
	inspect := previewInspectCommand()
	replay := previewReplayCommand()
	command.AddCommand(list, status, previewMakePermanentCommand(), stop, deleteCommand, inspect, replay, ipRulesCommand(), linkAccessCommand("preview"), accessKeyCommand("preview"))
	return command
}

func previewTargetArgs(command *cobra.Command, args []string) error {
	jsonOutput, _ := command.Flags().GetBool("json")
	if len(args) == 0 && !jsonOutput && previewDependenciesOf(command).isTerminal(command) {
		return nil
	}
	if len(args) == 0 {
		return localArgumentError("Name the port or address to share. For example: `" + command.CommandPath() + " 3000`")
	}
	if len(args) != 1 {
		return localArgumentError("Share one port or address at a time. For example: `" + command.CommandPath() + " 3000`")
	}
	_, err := parsePreviewTarget(args[0])
	return err
}

// previewInvalid is a usage failure wrapping kind, so the message reaches the user instead of the generic one.
func previewInvalid(kind error, message string) error {
	return usageError{err: fmt.Errorf("%w: %s", kind, message), publicMessage: message}
}

func runPreviewCobra(command *cobra.Command, args []string) error {
	if len(args) == 0 {
		return runShareScreen(command)
	}
	target, err := parsePreviewTarget(args[0])
	if err != nil {
		return err
	}
	if target.HostHeader, err = hostHeaderFlag(command, target.Scheme); err != nil {
		return err
	}
	ttl, err := command.Flags().GetDuration("ttl")
	if err != nil || ttl < 0 {
		return previewInvalid(ErrPreviewInvalidDuration, "ttl must be zero or a positive duration")
	}
	background, _ := command.Flags().GetBool("background")
	if background && ttl == 0 {
		ttl = previewUntilStoppedTTL
	} else if ttl > previewMaximumTTL {
		return previewInvalid(ErrPreviewInvalidDuration, "ttl must not exceed 24h")
	}
	allowed, err := viewerAllowList(command)
	if err != nil {
		return err
	}
	jsonOutput, err := command.Flags().GetBool("json")
	if err != nil {
		return err
	}
	rawDomains, err := command.Flags().GetStringSlice("domain")
	if err != nil {
		return err
	}
	domains, err := api.NormalizeLeaseDomains(rawDomains)
	if err != nil {
		return err
	}
	return runPreviewWithDomains(command, target, chosenAccess(command, allowed), ttl, background, jsonOutput, domains, allowed)
}

func runPreviewWithDomains(command *cobra.Command, target tunnellease.LeaseTarget, accessMode string, duration time.Duration, background bool, jsonOutput bool, domains, allowed []string) (resultErr error) {
	// The path only shapes the printed link: leases and carriers compare targets without it.
	linkTarget := target
	target.Path = ""
	// One live step from here until the temporary tunnel is ready; JSON output gets no progress text.
	var progress io.Writer = command.ErrOrStderr()
	if jsonOutput {
		progress = io.Discard
	}
	written := &firstWriteError{w: progress}
	if !background {
		_, _ = io.WriteString(written, previewHoldsTerminal)
	}
	preparing := hostruntimecmd.StartStep(command.Context(), written, "Preparing the tunnel...", false)
	defer preparing.End(false)
	stderr := preparing.Writer(command.ErrOrStderr())
	deps := previewDependenciesOf(command)
	machineID, err := deps.machineID()
	if err != nil {
		return previewFailure(ErrPreviewMachineNotConfigured.Error(), ErrPreviewMachineNotConfigured, err)
	}
	foregroundCtx, cancel := context.WithCancel(command.Context())
	defer cancel()
	// The production observer intentionally receives an empty owner ID. Hostd
	// mints the local owner-session ID and returns it over the loopback lease
	// boundary; injected test carriers retain the generated fallback below.
	carrier, err := deps.carrier(foregroundCtx, target, machineID, "")
	if err != nil {
		return closePreviewCarrier(command.Context(), carrier, err)
	}
	client, err := deps.client(command)
	if err != nil {
		return closePreviewCarrier(command.Context(), carrier, err)
	}
	if machineCarrier, ok := carrier.(interface {
		MachineAuthSource() (api.MachineAuthSource, error)
	}); ok {
		machineAuth, authErr := machineCarrier.MachineAuthSource()
		if authErr != nil {
			return closePreviewCarrier(command.Context(), carrier, authErr)
		}
		client.SetMachineAuth(machineAuth)
	}
	var leaseClient tunnellease.LeaseClient
	var leaseReader tunnellease.LeaseReader
	leases, err := tunnellease.NewAPILeaseClient(client)
	if err != nil {
		return err
	}
	domainClient := &previewDomainLeaseClient{
		APILeaseClient: leases, client: client, domains: append([]string(nil), domains...),
	}
	leaseClient, leaseReader = domainClient, domainClient
	if observer, ok := carrier.(interface {
		SetLeaseReader(tunnellease.LeaseReader) error
	}); ok {
		if err := observer.SetLeaseReader(leaseReader); err != nil {
			return closePreviewCarrier(command.Context(), carrier, err)
		}
	}
	// published: the link is up. madeHere: the live view made it permanent and says so itself.
	published, madeHere, foregroundLeaseID := false, false, ""
	defer func() {
		if published {
			resultErr = endPermanentPreview(command, domainClient, foregroundLeaseID, madeHere, jsonOutput, resultErr)
		}
	}()
	var ownerSessionID string
	var ownerLease tunnellease.OwnerSessionLease
	var ownerLeaseClient *tunnellease.LocalOwnerSessionClient
	var ownerLeaseMu sync.Mutex // guards ownerLeaseClient/ownerLease against a heartbeat reattach
	var heartbeatCancel context.CancelFunc
	var heartbeatDone chan struct{}
	var heartbeatErrors chan error
	var startHeartbeat func()
	retainOwnerLease := false
	cleanupOwnerLease := func() error {
		var cleanupErr error
		if heartbeatCancel != nil {
			heartbeatCancel()
			timer := time.NewTimer(2 * time.Second)
			select {
			case <-heartbeatDone:
				timer.Stop()
			case <-timer.C:
				cleanupErr = previewFailure(ErrPreviewOwnerSessionUnavailable.Error(), ErrPreviewOwnerSessionUnavailable, context.DeadlineExceeded)
			}
			timer.Stop()
		}
		var heartbeatErr error
		if heartbeatErrors != nil {
			select {
			case heartbeatErr = <-heartbeatErrors:
			default:
			}
		}
		var releaseErr error
		ownerLeaseMu.Lock()
		defer ownerLeaseMu.Unlock()
		if ownerLeaseClient != nil && ownerLease.ID != "" && !retainOwnerLease {
			// Made permanent: this computer's service goes on serving the temporary tunnel until its tunnel is up everywhere and
			// the open streams had their time; the server ends it then.
			permanent := madeHere || published && domainClient.becameTunnel(command.Context(), foregroundLeaseID)
			releaseCtx, releaseCancel := context.WithTimeout(context.WithoutCancel(command.Context()), 2*time.Second)
			if permanent {
				_, releaseErr = ownerLeaseClient.TransferBackground(releaseCtx, ownerLease, time.Now().UTC().Add(time.Hour))
			}
			if !permanent || releaseErr != nil {
				releaseErr = ownerLeaseClient.Release(releaseCtx, ownerLease)
			}
			releaseCancel()
		}
		if heartbeatErr != nil {
			heartbeatErr = previewFailure(ErrPreviewOwnerSessionUnavailable.Error(), ErrPreviewOwnerSessionUnavailable, heartbeatErr)
		}
		return previewFailure("temporary tunnel owner session cleanup failed", cleanupErr, heartbeatErr, releaseErr)
	}
	defer func() {
		if cleanupErr := cleanupOwnerLease(); cleanupErr != nil {
			resultErr = previewFailure("temporary tunnel failed and owner cleanup was incomplete", resultErr, cleanupErr)
		}
	}()
	ownerSessionKind := tunnellease.OwnerSessionForeground
	needsOwnerLease := false
	if marker, ok := carrier.(interface{ NeedsOwnerSessionLease() bool }); ok {
		needsOwnerLease = marker.NeedsOwnerSessionLease()
	}
	if background && !needsOwnerLease {
		return closePreviewCarrier(command.Context(), carrier, ErrPreviewOwnerSessionUnavailable)
	}
	if needsOwnerLease {
		ownerSessionKind = tunnellease.OwnerSessionLocalLease
		ownerLeaseClient, err = deps.owner()
		if err != nil {
			return closePreviewCarrier(command.Context(), carrier, previewFailure(ErrPreviewOwnerSessionUnavailable.Error(), ErrPreviewOwnerSessionUnavailable, err))
		}
		if background {
			expiresAt := time.Now().UTC().Add(duration)
			ownerLease, err = ownerLeaseClient.AcquireBackground(foregroundCtx, "", target, expiresAt)
		} else {
			ownerLease, err = ownerLeaseClient.Acquire(foregroundCtx, "", target)
		}
		if err != nil {
			return closePreviewCarrier(command.Context(), carrier, previewFailure(ErrPreviewOwnerSessionUnavailable.Error(), ErrPreviewOwnerSessionUnavailable, err))
		}
		if ownerLease.MachineID != machineID {
			return closePreviewCarrier(command.Context(), carrier, ErrPreviewOwnerSessionUnavailable)
		}
		ownerSessionID = ownerLease.OwnerSessionID
		startHeartbeat = func() {
			heartbeatContext, heartbeatStop := context.WithCancel(foregroundCtx)
			heartbeatCancel = heartbeatStop
			heartbeatDone = make(chan struct{})
			heartbeatErrors = make(chan error, 1)
			client, lease := ownerLeaseClient, ownerLease
			go func() {
				// pb update replaces the worker that holds this lease; reattach
				// to the new one instead of ending a running tunnel.
				err := tunnellease.KeepAliveReattaching(heartbeatContext, client, lease, deps.owner, func(next *tunnellease.LocalOwnerSessionClient, updated tunnellease.OwnerSessionLease) {
					ownerLeaseMu.Lock()
					ownerLeaseClient, ownerLease = next, updated
					ownerLeaseMu.Unlock()
				})
				if err != nil {
					heartbeatErrors <- err
					cancel()
				}
				close(heartbeatDone)
			}()
		}
		if !background {
			startHeartbeat()
		}
		if checker, ok := carrier.(interface {
			CheckOrigin(context.Context, tunnellease.LeaseTarget) error
		}); ok {
			if err := checker.CheckOrigin(foregroundCtx, target); err != nil {
				if foregroundCtx.Err() != nil {
					return closePreviewCarrier(command.Context(), carrier, previewFailure("temporary tunnel origin check was interrupted", foregroundCtx.Err(), err))
				}
				// As ngrok does, an app that is not running yet does not hold the temporary tunnel back (the console
				// publishes it the same way): the address answers "App not responding" until the app starts.
				if !jsonOutput {
					where := target.Address
					if _, port, splitErr := net.SplitHostPort(where); splitErr == nil {
						where = "port " + port
					}
					if _, err := fmt.Fprintf(stderr, "Nothing answers on %s yet; the address shows 'App not responding' until your app starts.\n", where); err != nil {
						return closePreviewCarrier(command.Context(), carrier, previewFailure("temporary tunnel output failed", err))
					}
				}
			}
		}
	} else {
		ownerSessionID, err = newPreviewOwnerSessionID()
		if err != nil {
			return closePreviewCarrier(command.Context(), carrier, previewFailure(ErrPreviewOwnerSessionUnavailable.Error(), ErrPreviewOwnerSessionUnavailable, err))
		}
	}
	targetCopy := target
	sessionDuration := duration
	var userDeadline *time.Time
	if background {
		deadline := ownerLease.ExpiresAt.UTC()
		userDeadline = &deadline
		sessionDuration = 0
	}
	preparing.End(true)
	// A progress writer that already failed (a closed stderr) stops the temporary tunnel before it is published.
	if err := written.Err(); err != nil {
		return closePreviewCarrier(command.Context(), carrier, previewFailure("temporary tunnel output failed", err))
	}
	starting := hostruntimecmd.StartStep(command.Context(), written, "Waiting for the address...", false)
	defer starting.End(false)
	readinessTimeout := tunnellease.LeasePublicationTimeout
	if len(domains) > 0 {
		// Self-hosted temporary tunnel readiness includes customer DNS and certificate
		// verification. Give the operator time to publish the displayed records.
		readinessTimeout = 15 * time.Minute
	}
	foreground, err := servepkg.StartForeground(foregroundCtx, servepkg.ForegroundConfig{
		Name:           "preview",
		Target:         &targetCopy,
		Duration:       sessionDuration,
		UserDeadline:   userDeadline,
		LeaseClient:    leaseClient,
		Carrier:        carrier,
		OwnerMachineID: machineID,
		OwnerSessionID: ownerSessionID, OwnerSessionKind: ownerSessionKind,
		AccessMode:   accessMode,
		ReadyTimeout: readinessTimeout,
		Stderr:       starting.Writer(command.ErrOrStderr()),
		DrainTimeout: 10 * time.Second,
	})
	starting.End(err == nil)
	if err != nil {
		if errors.Is(err, tunnellease.ErrCustomDomainRequired) {
			return previewFailure("this workspace requires a customer-owned domain on its own edges; rerun with `pb preview --domain <hostname>`, add the displayed DNS records, and retry", err)
		}
		if errors.Is(err, servepkg.ErrLeaseReadinessTimeout) {
			if onlyCause(err, servepkg.ErrLeaseReadinessTimeout) {
				if len(domains) > 0 {
					return commandRejection{reason: commandRejectPreviewDomainTimeout}
				}
				return commandRejection{reason: commandRejectPreviewTimeout}
			}
			return previewFailure("temporary tunnel readiness timed out", err)
		}
		if onlyCause(err, tunnellease.ErrLeaseExpired) {
			return commandRejection{reason: commandRejectPreviewExpired}
		}
		return previewFailure("temporary tunnel could not be started", err)
	}
	published, foregroundLeaseID = !background, foreground.Lease.ID
	if len(allowed) > 0 {
		if allowErr := savePreviewViewerAllowList(foregroundCtx, client, foreground.Lease.ID, allowed); allowErr != nil {
			// A temporary tunnel nobody on the list can open is stopped, so its address is never handed out as shared.
			cancel()
			rejection := commandRejection{reason: commandRejectPreviewAllowList, detail: viewerAllowFailureDetail(allowErr)}
			if waitErr := foreground.Wait(); waitErr != nil {
				return previewFailure("temporary tunnel allow list was not saved", rejection, waitErr)
			}
			// Returned alone, the refusal keeps its own message: what happened and who could open the temporary tunnel.
			return rejection
		}
		if _, err := fmt.Fprintln(command.ErrOrStderr(), viewerAllowSentence(allowed)); err != nil {
			cancel()
			waitErr := foreground.Wait()
			return previewFailure("temporary tunnel output failed", err, waitErr)
		}
	}
	if !background && !jsonOutput && previewDependenciesOf(command).isTerminal(command) {
		ended := make(chan error, 1)
		go func() { ended <- foreground.Wait(); close(ended) }()
		transfer := func(ctx context.Context, ttl time.Duration) (time.Time, error) {
			if ownerLeaseClient == nil || startHeartbeat == nil {
				return time.Time{}, ErrPreviewOwnerSessionUnavailable
			}
			deadline := time.Now().UTC().Add(ttl)
			if foreground.Lease.UserDeadline != nil && foreground.Lease.UserDeadline.Before(deadline) {
				deadline = *foreground.Lease.UserDeadline
			}
			heartbeatCancel()
			<-heartbeatDone
			// Drain errors before replacing the heartbeat channels.
			select {
			case err := <-heartbeatErrors:
				return time.Time{}, previewFailure("temporary tunnel heartbeat failed", ErrPreviewOwnerSessionUnavailable, err)
			default:
			}
			updated, err := ownerLeaseClient.TransferBackground(ctx, ownerLease, deadline)
			if err != nil {
				// A heartbeat reconciles a definitive failure. If transfer actually
				// committed, heartbeat conflicts; stop this temporary tunnel and release its owner
				// rather than claiming or abandoning uncertain background ownership.
				reconcileCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
				_, reconcileErr := ownerLeaseClient.Heartbeat(reconcileCtx, ownerLease)
				stop()
				if reconcileErr != nil {
					cancel()
					return time.Time{}, previewFailure("background temporary tunnel transfer could not be reconciled", err, reconcileErr)
				}
				startHeartbeat()
				return time.Time{}, err
			}
			ownerLease = updated
			retainOwnerLease = true
			return updated.ExpiresAt, nil
		}
		outcome, consoleErr := previewDependenciesOf(command).console(command, foreground.Lease, target, foreground.Lease.AccessMode, domains, client, ended, transfer)
		// A canceled UI may not have received a successful handoff response.
		// Only a displayed successful action relinquishes foreground ownership.
		if outcome.action != "background" {
			retainOwnerLease = false
		}
		cancel()
		waitErr := <-ended
		madeHere = outcome.action == "tunnel" && outcome.err == nil
		if outcome.output != "" {
			_, err = fmt.Fprint(command.OutOrStdout(), outcome.output)
		}
		return previewFailure("temporary tunnel stopped with an error", consoleErr, outcome.err, waitErr, err)
	}
	if foreground.Lease.State == "origin_unavailable" {
		// The URL is live but the app behind it is not answering: say so at once (stderr, so --json
		// stdout stays one lease) instead of waiting, as ngrok and Tailscale serve report a dead origin.
		if err := writePreviewOriginDown(command.Context(), command.ErrOrStderr(), carrier, target); err != nil {
			cancel()
			waitErr := foreground.Wait()
			return previewFailure("temporary tunnel output failed", err, waitErr)
		}
	}
	var domainObserverCancel context.CancelFunc
	var domainObserverDone <-chan error
	if jsonOutput {
		value := api.TunnelLease{}
		if len(domains) > 0 {
			value, err = client.GetTunnelLease(foregroundCtx, foreground.Lease.ID)
			if err != nil {
				cancel()
				waitErr := foreground.Wait()
				return previewFailure("read temporary tunnel domains", err, waitErr)
			}
		} else {
			value = tunnellease.LeaseToAPI(foreground.Lease)
		}
		if err := encodePreviewAPILease(command.OutOrStdout(), value); err != nil {
			cancel()
			waitErr := foreground.Wait()
			return previewFailure("temporary tunnel output failed", err, waitErr)
		}
	} else {
		if err := writePreviewReady(command.OutOrStdout(), foreground.Lease.Endpoint, linkTarget); err != nil {
			cancel()
			waitErr := foreground.Wait()
			return previewFailure("temporary tunnel output failed", err, waitErr)
		}
		if len(allowed) == 0 {
			fmt.Fprintln(command.OutOrStdout(), whoCanOpenLine("preview", foreground.Lease.ID, foreground.Lease.AccessMode, foreground.Lease.EffectiveAccess))
		}
		if line := api.FreeBrowserGateLine(foreground.Lease.EffectiveAccess, foreground.Lease.UpgradeURL); line != "" {
			fmt.Fprintln(command.OutOrStdout(), line)
		}
	}
	// Background output is one canonical lease, including its domain projection.
	// Only the foreground process owns a stream of subsequent domain events.
	if len(domains) > 0 && !background {
		observerCtx, observerCancel := context.WithCancel(foregroundCtx)
		domainObserverCancel = observerCancel
		done := make(chan error, 1)
		domainObserverDone = done
		observe := func(domain api.TunnelDomain) error {
			return writePreviewDomainStatus(command.OutOrStdout(), domain)
		}
		if jsonOutput {
			observe = func(domain api.TunnelDomain) error {
				return writePreviewDomainJSON(command.OutOrStdout(), foreground.Lease.ID, domain)
			}
		}
		go func() {
			observeErr := observePreviewDomainChanges(observerCtx, client, foreground.Lease.ID, domains, observe)
			if observeErr != nil {
				cancel()
			}
			done <- observeErr
			close(done)
		}()
	}
	if background {
		cancel()
	}
	waitErr := foreground.Wait()
	var observerErr error
	if domainObserverCancel != nil {
		domainObserverCancel()
		observerErr = <-domainObserverDone
	}
	if err := errors.Join(waitErr, observerErr); err != nil {
		return previewFailure("temporary tunnel ended before the requested domain state was reached", waitErr, observerErr)
	}
	if background {
		retainOwnerLease = true
	}
	return nil
}

func runPreviewStatusCobra(command *cobra.Command, args []string) error {
	client, err := previewDependenciesOf(command).client(command)
	if err != nil {
		return err
	}
	lease, err := client.GetTunnelLease(command.Context(), args[0])
	if err != nil {
		return err
	}
	jsonOutput, _ := command.Flags().GetBool("json")
	if jsonOutput {
		return encodePreviewAPILease(command.OutOrStdout(), lease)
	}
	return writePreviewLeaseTable(command.OutOrStdout(), []api.TunnelLease{lease})
}

func previewAllFlag(command *cobra.Command) {
	command.Flags().Bool("all", false, "include ended ones (kept 30 days after they end)")
}

func runPreviewListCobra(command *cobra.Command, _ []string) error {
	client, err := previewDependenciesOf(command).client(command)
	if err != nil {
		return err
	}
	cursor, limit, err := tunnelPageFlags(command)
	if err != nil {
		return err
	}
	filters := inventoryFilters(command)
	// Ended temporary tunnels stay listable for their 30 days of retention, but only on request.
	if all, _ := command.Flags().GetBool("all"); !all && filters.Get("state") == "" {
		filters.Set("state", "active")
	}
	page, err := client.ListTunnelLeasesFiltered(command.Context(), cursor, limit, filters)
	if err != nil {
		return err
	}
	jsonOutput, err := command.Flags().GetBool("json")
	if err != nil {
		return err
	}
	if jsonOutput {
		return encodePreviewLeasePage(command.OutOrStdout(), page)
	}
	if err := writePreviewLeaseTable(command.OutOrStdout(), page.Items); err != nil {
		return err
	}
	writePageTotal(command.ErrOrStderr(), len(page.Items), page.Total, "temporary tunnels")
	return writeInventoryContinuation(command, nil, page.NextCursor, limit)
}

func runPreviewStopCobra(command *cobra.Command, args []string) error {
	client, err := previewDependenciesOf(command).client(command)
	if err != nil {
		return err
	}
	lease, err := client.GetTunnelLease(command.Context(), args[0])
	if err != nil {
		return err
	}
	key, err := api.NewTunnelLeaseIdempotencyKey()
	if err != nil {
		return fmt.Errorf("stop temporary tunnel: create idempotency key: %w", err)
	}
	stopped, err := client.StopTunnelLease(command.Context(), lease, key)
	if err != nil {
		return err
	}
	jsonOutput, err := command.Flags().GetBool("json")
	if err != nil {
		return err
	}
	if jsonOutput {
		return encodePreviewAPILease(command.OutOrStdout(), stopped)
	}
	_, err = fmt.Fprintf(command.OutOrStdout(), "Stopped %s.\n", stopped.ID)
	return err
}

// previewStopCompletion reads the daemon's cached live temporary tunnels: one server list call took ~1.7 s, far past the
// shell completion deadline, so <TAB> never offered anything.
func previewStopCompletion(command *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return localCompletion(command, "tunnel", "", toComplete)
}

func parsePreviewTarget(raw string) (tunnellease.LeaseTarget, error) {
	value := strings.TrimSpace(raw)
	if value == "" || len(value) > 512 || containsPreviewControl(value) {
		return tunnellease.LeaseTarget{}, previewInvalid(ErrPreviewInvalidTarget, "target is empty or contains invalid characters")
	}
	if isDecimal(value) {
		port, err := strconv.ParseUint(value, 10, 16)
		if err != nil || port == 0 {
			return tunnellease.LeaseTarget{}, previewInvalid(ErrPreviewInvalidTarget, "port must be between 1 and 65535")
		}
		return tunnellease.LeaseTarget{Scheme: "http", Address: net.JoinHostPort("127.0.0.1", strconv.FormatUint(port, 10))}, nil
	}
	if strings.HasPrefix(value, "/") {
		return parsePreviewUnixPath(value)
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme == "" {
		return tunnellease.LeaseTarget{}, previewInvalid(ErrPreviewInvalidTarget, "use a port, absolute Unix path, or URL")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme == "unix" {
		if parsed.Host != "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Opaque != "" {
			return tunnellease.LeaseTarget{}, previewInvalid(ErrPreviewInvalidTarget, "Unix targets must be unix:///absolute/path")
		}
		return parsePreviewUnixPath(parsed.Path)
	}
	if scheme != "http" && scheme != "https" && scheme != "h2c" && scheme != "tcp" {
		return tunnellease.LeaseTarget{}, previewInvalid(ErrPreviewInvalidTarget, "unsupported target scheme: use http, https, h2c, tcp or unix")
	}
	if parsed.User != nil || parsed.Opaque != "" || parsed.Fragment != "" || parsed.Hostname() == "" {
		return tunnellease.LeaseTarget{}, previewInvalid(ErrPreviewInvalidTarget, "target URL must be scheme://host[:port][/path], without a user or #fragment")
	}
	// A path (and query) is where the printed temporary tunnel link opens; the whole app is still shared, as with a browser bookmark.
	path := ""
	if scheme != "tcp" {
		path = parsed.EscapedPath()
		if parsed.RawQuery != "" {
			path += "?" + parsed.RawQuery
		}
		if path == "/" {
			path = ""
		}
	} else if parsed.Path != "" && parsed.Path != "/" || parsed.RawQuery != "" {
		return tunnellease.LeaseTarget{}, previewInvalid(ErrPreviewInvalidTarget, "a tcp target has no path")
	}
	portText := parsed.Port()
	if portText == "" {
		switch scheme {
		case "http", "h2c":
			portText = "80"
		case "https":
			portText = "443"
		default:
			return tunnellease.LeaseTarget{}, previewInvalid(ErrPreviewInvalidTarget, "a tcp target must include a port")
		}
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil || port == 0 {
		return tunnellease.LeaseTarget{}, previewInvalid(ErrPreviewInvalidTarget, "target port must be between 1 and 65535")
	}
	return tunnellease.LeaseTarget{Scheme: scheme, Address: net.JoinHostPort(parsed.Hostname(), strconv.FormatUint(port, 10)), Path: path}, nil
}

func parsePreviewUnixPath(path string) (tunnellease.LeaseTarget, error) {
	path = strings.TrimSpace(path)
	if !filepath.IsAbs(path) || path == "/" || len(path) > 512 || containsPreviewControl(path) {
		return tunnellease.LeaseTarget{}, previewInvalid(ErrPreviewInvalidTarget, "Unix target must be a non-root absolute path")
	}
	return tunnellease.LeaseTarget{Scheme: "unix", Address: filepath.Clean(path)}, nil
}

func isDecimal(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func containsPreviewControl(value string) bool {
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func newPreviewOwnerSessionID() (string, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}
	return "session_" + id.String(), nil
}

// previewHoldsTerminal is the first thing a foreground pb preview says.
const previewHoldsTerminal = "Runs in this terminal: Ctrl+C ends it. To keep it, add --background, or use pb tunnel create.\n"

func writePreviewReady(writer io.Writer, endpoint string, target tunnellease.LeaseTarget) error {
	if strings.TrimSpace(endpoint) == "" {
		return fmt.Errorf("%w: readiness did not include an endpoint", tunnellease.ErrSessionInvalid)
	}
	_, err := fmt.Fprintf(writer, "Tunnel ready\n%s -> %s\n\nPress Ctrl+C to stop\n", previewLink(endpoint, target), formatPreviewTarget(target))
	return err
}

// previewLink is the public endpoint opened at the target's path, if it named one.
func previewLink(endpoint string, target tunnellease.LeaseTarget) string {
	if target.Path == "" {
		return endpoint
	}
	return strings.TrimSuffix(endpoint, "/") + target.Path
}

func formatPreviewTarget(target tunnellease.LeaseTarget) string {
	if target.Scheme == "unix" {
		return "unix://" + target.Address
	}
	if target.HostHeader != "" {
		return target.Scheme + "://" + target.Address + " (Host: " + target.HostHeader + ")"
	}
	return target.Scheme + "://" + target.Address
}

func encodePreviewAPILease(writer io.Writer, value api.TunnelLease) error {
	encoder := json.NewEncoder(writer)
	encoder.SetEscapeHTML(false)
	return encoder.Encode(value)
}

func encodePreviewLeasePage(writer io.Writer, page api.TunnelLeasePage) error {
	encoder := json.NewEncoder(writer)
	encoder.SetEscapeHTML(false)
	return encoder.Encode(page)
}

func writePreviewLeaseTable(writer io.Writer, items []api.TunnelLease) error {
	if len(items) == 0 {
		_, err := io.WriteString(writer, "No temporary tunnels. Share a port with pb preview 3000.\n")
		return err
	}
	table := tabwriter.NewWriter(writer, 0, 4, 2, ' ', 0)
	fmt.Fprintln(table, "LINK\tACCESS\tAPP\tSTATE\tENDS\tID")
	for _, item := range items {
		ends := "when stopped"
		if link := previewShareLink(item, ""); link.deadline != nil {
			ends = relativeTime(link.deadline)
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\n", item.Endpoint, item.AccessMode, formatPreviewTarget(tunnellease.LeaseTarget{Scheme: item.Target.Scheme, Address: item.Target.Address, HostHeader: item.Target.HostHeader}), item.State, ends, item.ID)
	}
	return table.Flush()
}

// writePreviewOriginDown names the app address the owner reported down and, from one local dial,
// why it is not answering.
func writePreviewOriginDown(ctx context.Context, writer io.Writer, carrier any, target tunnellease.LeaseTarget) error {
	reason := "not answering"
	if checker, ok := carrier.(interface {
		CheckOrigin(context.Context, tunnellease.LeaseTarget) error
	}); ok {
		err := checker.CheckOrigin(ctx, target)
		if err == nil {
			return nil // it came back since the owner's report; the lease turns ready on its own
		}
		switch originhealth.Classify(err) {
		case originhealth.ReasonRefused:
			reason = "connection refused"
		case originhealth.ReasonTimeout:
			reason = "timed out"
		case originhealth.ReasonUnreachable:
			reason = "unreachable"
		}
	}
	_, err := fmt.Fprintf(writer, "Your app at %s isn't answering (%s); the address shows 'App not responding' until it does, and recovers on its own.\n", target.Address, reason)
	return err
}

// firstWriteError remembers the first failed write: the step helper prints progress without returning errors.
type firstWriteError struct {
	mu  sync.Mutex
	w   io.Writer
	err error
}

func (f *firstWriteError) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	f.mu.Lock()
	defer f.mu.Unlock()
	if err != nil && f.err == nil {
		f.err = err
	}
	return n, err
}

func (f *firstWriteError) Err() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}
