package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	sessionauth "github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/spf13/cobra"
)

// relayListResult is one Paperboat relay region (no relay id: its servers are not shown) or one of the
// owner's own relays, which keep their id and name.
type relayListResult struct {
	RelayID    string `json:"relay_id,omitempty"`
	Name       string `json:"name"`
	Region     string `json:"region,omitempty"`
	Source     string `json:"source"`
	Status     string `json:"status"`
	ObservedAt int64  `json:"observed_at,omitempty"`
	// This machine's best connect time to the region's relays (under an hour old); absent until measured.
	LatencyMillis *int64 `json:"latency_ms,omitempty"`
	// UnavailableReason says which condition failed while the status is unavailable (the first relay's, per region):
	// not_ready (the control plane does not list it ready), no_fresh_probe (this machine has not reached it in
	// relayProbeFreshSeconds and the control plane's observation is old or its lease passed), not_listed.
	UnavailableReason string `json:"unavailable_reason,omitempty"`
}

func actionRelayList(command *cobra.Command, _ []string) error {
	cfg, err := config.Load(configPathFlag(command))
	if err != nil {
		return err
	}
	if server, _ := command.Flags().GetString("server"); strings.TrimSpace(server) != "" {
		cfg.ServerURL, err = config.NormalizeServerURL(server)
		if err != nil {
			return err
		}
	}
	source, err := sessionauth.NewSource(cfg)
	if err != nil {
		return err
	}
	credential, err := source.Credential()
	if err != nil {
		return err
	}
	client := api.New(cfg.ServerURL, credential, nil)
	selfhost, pool, err := client.SelfhostInventory(command.Context(), "relay")
	if err != nil {
		return friendlyCommandError(err)
	}
	_, _, err = startLocalDaemonAndWait(command.Context(), cfg, installDependenciesOf(command.Context()).installService)
	if err != nil {
		return err
	}
	paths, err := hostDependenciesOf(command.Context()).daemonPaths()
	if err != nil {
		return err
	}
	local, err := localapi.NewClient(paths.SocketPath, 45*time.Second)
	if err != nil {
		return err
	}
	inventory, err := local.RelayInventory(command.Context())
	if err != nil {
		return fmt.Errorf("verified native relay inventory: %w", err)
	}
	hosted, err := client.ListHostedRelays(command.Context())
	if err != nil {
		return friendlyCommandError(err)
	}
	names := make(map[string]string, len(hosted.Items))
	for _, region := range hosted.Items {
		names[region.ID] = region.Name
	}
	results := relayListResults(inventory, selfhost, names, pool.Mode, time.Now())
	if err := addRelayLatency(command.Context(), client, results); err != nil {
		fmt.Fprintf(command.ErrOrStderr(), "Latency is not shown: %v\n", err)
	}
	jsonOutput, _ := command.Flags().GetBool("json")
	if jsonOutput {
		return json.NewEncoder(command.OutOrStdout()).Encode(struct {
			Schema   string            `json:"schema"`
			PoolMode string            `json:"pool_mode"`
			Relays   []relayListResult `json:"relays"`
		}{Schema: "paperboat.relay-list/v1", PoolMode: pool.Mode, Relays: results})
	}
	writer := tabwriter.NewWriter(command.OutOrStdout(), 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(writer, "REGION\tNAME\tSOURCE\tSTATUS\tLATENCY")
	for _, result := range results {
		region := result.Region
		if region == "" {
			region = "-"
		}
		latency := "-"
		if result.LatencyMillis != nil {
			latency = fmt.Sprintf("%d ms", *result.LatencyMillis)
		}
		_, _ = fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%s\n", region, result.Name, result.Source, result.Status, latency)
	}
	return writer.Flush()
}

// relayListResults shows each Paperboat relay region once (ready while any of its relays is; names come
// from regionNames, the region id when unknown) and each of the owner's own relays by name.
func relayListResults(inventory localapi.RelayInventory, selfhost []api.SelfhostInstallation, regionNames map[string]string, poolMode string, now time.Time) []relayListResult {
	metadata := make(map[string]api.SelfhostInstallation, len(selfhost))
	for _, installation := range selfhost {
		metadata[installation.NodeID] = installation
	}
	results := make([]relayListResult, 0, len(inventory.Candidates)+len(selfhost))
	seen := make(map[string]bool, len(inventory.Candidates))
	regions := map[string]int{}
	nowUnix := now.Unix()
	for _, candidate := range inventory.Candidates {
		if !slices.Contains(candidate.Roles, "relay") || !slices.Contains(candidate.Transports, "derp_quic") {
			continue
		}
		installation, isSelfhost := metadata[candidate.NodeID]
		if poolMode == "self-hosted-only" && (!isSelfhost || installation.ScopeKind == "global" || !installation.Selected) {
			continue
		}
		if poolMode == "managed-only" && isSelfhost && installation.ScopeKind != "global" {
			continue
		}
		// Ready when the control plane saw it lately or this machine's own probe reached it lately: an idle machine's
		// signed inventory is minutes old, and judging only that showed every reachable relay as unavailable (G-32).
		observed := candidate.ObservedAt <= nowUnix && nowUnix-candidate.ObservedAt <= 15
		probed := candidate.RTTMillis > 0 && candidate.ProbedAt <= nowUnix && nowUnix-candidate.ProbedAt <= relayProbeFreshSeconds
		// A relay's lease (ExpiresAt) is about 30 s past its observation, so it bounds only the observation; this
		// machine's own fresh probe stands on its own (rehearsal 3 on c21d05d370: both relays reached, listed unavailable).
		ready := candidate.State == "ready" && (observed && candidate.ExpiresAt > nowUnix || probed || candidate.Unmeasured)
		status, reason := "unavailable", "no_fresh_probe"
		if ready {
			status, reason = "reported_ready", ""
		} else if candidate.State != "ready" {
			reason = "not_ready"
		}
		seen[candidate.NodeID] = true
		if isSelfhost && installation.ScopeKind != "global" {
			results = append(results, relayListResult{RelayID: candidate.NodeID, Name: installation.Name, Region: candidate.Region, Source: "self-hosted", Status: status, ObservedAt: candidate.ObservedAt, LatencyMillis: localRTT(candidate, probed, nil), UnavailableReason: reason})
			continue
		}
		i, ok := regions[candidate.Region]
		if !ok {
			name := cmp.Or(regionNames[candidate.Region], candidate.Region)
			i = len(results)
			regions[candidate.Region] = i
			results = append(results, relayListResult{Name: name, Region: candidate.Region, Source: "paperboat", Status: "unavailable", UnavailableReason: reason})
		}
		if ready {
			results[i].Status, results[i].ObservedAt, results[i].UnavailableReason = status, max(results[i].ObservedAt, candidate.ObservedAt), ""
		}
		results[i].LatencyMillis = localRTT(candidate, probed, results[i].LatencyMillis)
	}
	for _, installation := range selfhost {
		if poolMode != "managed-only" && installation.Selected && installation.ScopeKind != "global" && !seen[installation.NodeID] {
			results = append(results, relayListResult{RelayID: installation.NodeID, Name: installation.Name, Region: installation.Region, Source: "self-hosted", Status: "unavailable", UnavailableReason: "not_listed"})
		}
	}
	return results
}

// relayProbeFreshSeconds is how old this machine's own probe of a relay may be to count it reachable (the daemon
// probes about every minute).
const relayProbeFreshSeconds = 300

// localRTT is the faster of best and this machine's own fresh probe of candidate.
func localRTT(candidate localapi.RelayCandidate, probed bool, best *int64) *int64 {
	if !probed || best != nil && *best <= candidate.RTTMillis {
		return best
	}
	rtt := candidate.RTTMillis
	return &rtt
}

// addRelayLatency fills in this machine's latest connect time to each relay, as its daemon reported it to the server.
func addRelayLatency(ctx context.Context, client *api.Client, results []relayListResult) error {
	machineID, err := configuredMachineID()
	if err != nil {
		return err
	}
	items, err := client.MachineLatencies(ctx, machineID)
	if err != nil {
		return err
	}
	setRelayLatency(results, items)
	return nil
}

// setRelayLatency gives each row its region's best time: Paperboat's regions from Paperboat's relays, the
// owner's own relays from the owner's own servers of that region.
func setRelayLatency(results []relayListResult, items []api.MachineLatency) {
	type key struct {
		region     string
		selfHosted bool
	}
	best := make(map[key]int64, len(items))
	for _, item := range items {
		if item.Role == "relay" {
			best[key{item.Region, item.SelfHosted}] = item.RTTMillis
		}
	}
	for i := range results {
		if rtt, ok := best[key{results[i].Region, results[i].Source == "self-hosted"}]; ok && results[i].LatencyMillis == nil { // this machine's own probe first
			results[i].LatencyMillis = &rtt
		}
	}
}
