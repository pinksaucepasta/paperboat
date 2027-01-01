package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/shared/prompt"
	"github.com/pinksaucepasta/paperboat/shared/tunnelrouterules"
	"github.com/spf13/cobra"
)

func tunnelCreateDomainError(tunnelID, hostname, routeID, stage string, err error) error {
	return &TunnelCreateChangedError{TunnelID: tunnelID, Stage: "custom domain " + hostname + " " + stage, Outcome: "failed", RecoveryCommand: fmt.Sprintf("pb tunnel domain add %s %s --route %s", tunnelID, hostname, routeID), Cause: err}
}

// checkTunnelDomains refuses a hostname under no verified domain before anything is created. The server decides the rest, and
// all of it when this account may not list domains.
func checkTunnelDomains(ctx context.Context, client *api.Client, hostnames []string) error {
	if len(hostnames) == 0 {
		return nil
	}
	domains, err := client.ListWorkspaceDomains(ctx)
	if err != nil {
		return nil
	}
	for _, hostname := range hostnames {
		// As the server's workspacedomain.Covering: the domain itself, one label under it, or a wildcard anywhere under a verified one.
		base, wildcard := strings.CutPrefix(hostname, "*.")
		_, parent, _ := strings.Cut(base, ".")
		verified, above, waiting := false, false, ""
		for _, d := range domains {
			if d.Purpose != api.DomainForTunnels || !strings.HasSuffix("."+base, "."+d.Hostname) {
				continue
			}
			above = above || d.State == "verified"
			if d.Hostname != base && (wildcard || d.Hostname != parent) {
				continue
			}
			if d.State == "verified" {
				verified = true
			} else if len(d.Hostname) > len(waiting) {
				waiting = d.Hostname
			}
		}
		verified = verified || above && (wildcard || waiting != "")
		switch {
		case verified:
		case waiting != "":
			return domainRefusal(fmt.Sprintf("%s cannot be used yet: the domain %s is not verified. Nothing was created. Add the DNS records `pb domain show %s` lists, run `pb domain verify %s`, then run this command again", hostname, waiting, waiting, waiting))
		default:
			return domainRefusal(hostname + " is not directly under a domain this workspace has for tunnels. Nothing was created. Add the domain with `pb domain add <domain>`, verify it, then run this command again")
		}
	}
	return nil
}

func tunnelCreateJournalError(tunnelID, stage, recovery string, err error) error {
	return &TunnelCreateChangedError{
		TunnelID:         tunnelID,
		Stage:            stage,
		Outcome:          "has an uncertain outcome",
		OutcomeUncertain: true,
		RecoveryCommand:  recovery,
		Cause:            err,
	}
}

func tunnelCreateHumanOutput(result tunnelCreateOutput, origin string) string {
	verb := "Created"
	if result.Replayed {
		verb = "Resumed"
	}
	var output strings.Builder
	fmt.Fprintf(&output, "%s tunnel %s (%s)\n", verb, result.Tunnel.Name, result.Tunnel.ID)
	if len(result.AllowedViewers) > 0 {
		fmt.Fprintln(&output, viewerAllowSentence(result.AllowedViewers))
	} else if result.Route != nil && result.Tunnel.AccessMode == "public" && result.Route.Protocol != "http" {
		fmt.Fprintln(&output, "Who can open it: anyone with the address, without pb")
	} else {
		fmt.Fprintln(&output, whoCanOpenLine(result.Tunnel.Name, result.Tunnel.AccessMode, result.Tunnel.EffectiveAccess, result.Tunnel.OpenToAccessRules))
	}
	if result.Pending {
		fmt.Fprintln(&output, "Serving is pending until the tunnel has a hostname under a verified domain")
	}
	port := ""
	if result.Route != nil {
		port = publicRoutePort(*result.Route)
	}
	switch {
	case result.Tunnel.StableEndpoint == "" && port != "":
		fmt.Fprintf(&output, "Public address: %s\n", tunnelAddress(result.Tunnel))
	case result.Tunnel.StableEndpoint == "":
		fmt.Fprintln(&output, "Public address: waiting for a hostname under a verified domain (pb domain list)")
		if len(result.Domains) == 0 {
			if result.Route != nil {
				fmt.Fprintf(&output, "Next: `pb tunnel domain add %s HOSTNAME --route %s` with a name under a verified domain (`pb domain add <domain>`).\n", result.Tunnel.ID, result.Route.ID)
			} else {
				fmt.Fprintf(&output, "Next: run `pb tunnel route list %s`, then `pb tunnel domain add` a name under a verified domain.\n", result.Tunnel.ID)
			}
		}
	case port != "":
		protocol := strings.ToUpper(result.Route.Protocol)
		if result.UDPRoute != nil {
			protocol = "TCP and UDP"
		}
		fmt.Fprintf(&output, "%s (%s) to %s\n", portEndpoint(*result.Route, port), protocol, origin)
	default:
		fmt.Fprintf(&output, "%s to %s\n", result.Tunnel.StableEndpoint, origin)
		if line := api.FreeBrowserGateLine(result.Tunnel.EffectiveAccess, result.Tunnel.UpgradeURL); line != "" {
			fmt.Fprintln(&output, line)
		}
	}
	if result.Pending {
		fmt.Fprintf(&output, "Status: pending (%s)", tunnelOperationHuman(result.Operation))
	} else {
		fmt.Fprintf(&output, "Status: %s", tunnelOperationHuman(result.Operation))
	}
	for _, domain := range result.Domains {
		fmt.Fprintf(&output, "\nAlso at: %s", tunnelDomainText(domain.Domain))
	}
	if result.Recovery != "" {
		fmt.Fprintf(&output, "\nNext: %s", result.Recovery)
	}
	return output.String()
}

// tunnelDomainText is where a hostname of your own is reached: a web link with its certificate.
func tunnelDomainText(domain api.TunnelDomain) string {
	return fmt.Sprintf("https://%s (certificate: %s)", domain.Hostname, tunnelCertificateText(domain))
}

// tunnelCertificateText is a hostname's certificate state: a renewal that failed says until when the old one works.
func tunnelCertificateText(domain api.TunnelDomain) string {
	certificate := domain.Certificate
	var text string
	switch {
	case certificate.Failure != nil && domain.State == "ready" && certificate.ExpiresAt != nil:
		text = "Renewal failed. Works until " + certificate.ExpiresAt.Format(time.RFC3339)
	case certificate.Failure != nil && domain.State == "tls_error":
		text = "Certificate failed"
	default:
		return certificate.State
	}
	if reason, ok := certificate.Failure["message"].(string); ok {
		text += ". " + reason
	}
	return text
}

// publicRoutePort is the public port of a TCP or UDP route, "" for any other.
func publicRoutePort(route api.TunnelRoute) string {
	switch {
	case route.Protocol == "tcp" && route.PublicTCPPort != 0:
		return strconv.Itoa(int(route.PublicTCPPort))
	case route.Protocol == "udp" && route.PublicUDPPort != 0:
		return strconv.Itoa(int(route.PublicUDPPort))
	}
	return ""
}

// The name is optional: a terminal is asked (with a generated name ready), a script gets a generated name.
func tunnelCreateNameArgs(command *cobra.Command, args []string) error {
	if len(args) <= 2 {
		return nil
	}
	return localArgumentError("tunnel create takes a name and what to share: `pb tunnel create web 3000`")
}

// tunnelCreateTarget takes what to share from the arguments (web 3000, or 3000 alone) into --from, and returns the name.
func tunnelCreateTarget(command *cobra.Command, args []string) ([]string, error) {
	if sharedTargetFlag(command) {
		if len(args) == 2 {
			return nil, localArgumentError("name what to share once: as an argument, or with --port, --tcp, --udp, --from or --service")
		}
		return args, nil
	}
	if len(args) == 0 {
		return args, nil
	}
	if last := args[len(args)-1]; strings.HasPrefix(strings.ToLower(last), "udp://") { // temporary tunnels have no UDP, so their parser does not know it
		if err := command.Flags().Set("from", last); err != nil {
			return nil, err
		}
		if len(args) == 1 {
			return []string{generatedTunnelName()}, nil
		}
		return args[:1], nil
	}
	target, err := parseTemporaryTarget(args[len(args)-1])
	if err != nil && len(args) == 1 {
		return args, nil // a name on its own
	}
	if err != nil {
		return nil, err
	}
	if target.Path != "" {
		return nil, localArgumentError("a tunnel serves the whole app; leave the path out")
	}
	if err := command.Flags().Set("from", formatTemporaryTarget(target)); err != nil {
		return nil, err
	}
	if len(args) == 1 {
		return []string{generatedTunnelName()}, nil
	}
	return args[:1], nil
}

// generatedTunnelName is "tunnel-" and six random lowercase letters and digits.
func generatedTunnelName() string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	var random [6]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "tunnel-" + strconv.FormatInt(time.Now().UnixNano()%1_000_000, 10)
	}
	name := []byte("tunnel-")
	for _, b := range random {
		name = append(name, alphabet[int(b)%len(alphabet)])
	}
	return string(name)
}

func validateTunnelCreateName(name string) error {
	if !validTunnelCLIName(name, 63) {
		return errors.New("name must be 1-63 ASCII letters, digits, '.', '_' or '-' and cannot start with punctuation")
	}
	return nil
}

func tunnelCreateCommand() *cobra.Command {
	command := tunnelCommand("create [name] [port|url]", "Create a tunnel", tunnelCreateNameArgs, func(command *cobra.Command, args []string) (runErr error) {
		args, err := tunnelCreateTarget(command, args)
		if err != nil {
			return err
		}
		if interactive := tunnelDependenciesOf(command.Context()).isTerminal(command) && !jsonOutputRequested(command); interactive && len(args) == 0 && !sharedTargetFlag(command) {
			return runShareScreen(command)
		}
		if len(args) == 0 && (jsonOutputRequested(command) || !tunnelDependenciesOf(command.Context()).isTerminal(command)) {
			args = []string{generatedTunnelName()}
		}
		if len(args) == 0 {
			input, _ := command.InOrStdin().(*os.File)
			name, err := tunnelDependenciesOf(command.Context()).promptName(prompt.TextOptions{Context: command.Context(), Title: "Create a tunnel", Description: "Choose a name for this tunnel. It keeps running after this command exits.", Placeholder: "my-app", Initial: generatedTunnelName(), Stdin: input, Output: command.ErrOrStderr(), Validate: validateTunnelCreateName})
			if interactiveCanceled(err) {
				return nil
			}
			if err != nil {
				return err
			}
			args = []string{name}
		}
		name := args[0]
		if err := validateTunnelCreateName(name); err != nil {
			return localArgumentError(err.Error())
		}
		origin, _ := command.Flags().GetString("from")
		serviceRef, _ := command.Flags().GetString("service")
		port, _ := command.Flags().GetInt("port")
		tcpPort, _ := command.Flags().GetInt("tcp")
		udpPort, _ := command.Flags().GetInt("udp")
		named := 0
		for _, set := range []bool{origin != "", serviceRef != "", port != 0, tcpPort != 0 || udpPort != 0} {
			if set {
				named++
			}
		}
		if named != 1 {
			return localArgumentError("say what to share, for example `pb tunnel create web 3000` (or one of --port, --from, --service, and --tcp or --udp or both)")
		}
		for _, value := range []int{port, tcpPort, udpPort} {
			if value < 0 || value > 65535 {
				return localArgumentError("port must be between 1 and 65535")
			}
		}
		switch {
		case port != 0:
			origin = fmt.Sprintf("http://127.0.0.1:%d", port)
		case tcpPort != 0:
			origin = fmt.Sprintf("tcp://127.0.0.1:%d", tcpPort)
		case udpPort != 0:
			origin = fmt.Sprintf("udp://127.0.0.1:%d", udpPort)
		}
		var service *api.TunnelServiceInput
		var device, pin string
		if serviceRef != "" {
			client, ctx, err := tunnelClient(command)
			if err != nil {
				return err
			}
			if service, origin, device, err = tunnelService(ctx, client, serviceRef); err != nil {
				return err
			}
		}
		udpAddress := ""
		if tcpPort != 0 && udpPort != 0 {
			udpAddress = fmt.Sprintf("127.0.0.1:%d", udpPort)
		}
		subdomain, _ := command.Flags().GetString("subdomain")
		allowed, err := viewerAllowList(command)
		if err != nil {
			return err
		}
		expiry, _ := command.Flags().GetDuration("ttl")
		if command.Flags().Changed("ttl") && expiry <= 0 {
			return localArgumentError("ttl must be greater than zero")
		}
		scheme, address, err := splitTunnelOrigin(origin)
		if err != nil {
			// splitTunnelOrigin returns only command-owned constraint text, never the value.
			return localArgumentError(err.Error())
		}
		if command.Flags().Changed("tls-pin") && (device == "" || scheme != "https") {
			return localArgumentError("--tls-pin is for a device shared over https, such as --service nas:443")
		}
		hostHeader, err := hostHeaderFlag(command, scheme)
		if err != nil {
			return err
		}
		mode := chosenAccess(command, allowed)
		region, err := regionFlag(command, scheme)
		if err != nil {
			return err
		}
		if region != "" && mode != "" && mode != "public" {
			return localArgumentError("--region is for public TCP and UDP tunnels")
		}
		domains, _ := command.Flags().GetStringSlice("domain")
		asked := tunnelrouterules.NewTunnel{Scheme: scheme, Access: mode, People: len(allowed) > 0, Subdomain: subdomain != "", Domain: len(domains) > 0, HostHeader: hostHeader}
		problem := tunnelFlagProblem(asked)
		if asked.Scheme = "udp"; problem == "" && udpAddress != "" {
			problem = tunnelFlagProblem(asked)
		}
		if problem != "" {
			return localArgumentError(problem)
		}
		if scheme == "udp" || udpAddress != "" {
			mode = "public"
			fmt.Fprintln(command.ErrOrStderr(), "This address will be open to everyone: anyone can send to a UDP tunnel, without signing in, whatever your workspace's default access is. Limit who can with `pb tunnel ip-rules`.")
		}
		acknowledged, err := confirmAbusedUDP(command, scheme, address)
		if udpAddress != "" {
			acknowledged, err = confirmAbusedUDP(command, "udp", udpAddress)
		}
		if err != nil {
			return err
		}
		var expires *time.Time
		if expiry > 0 {
			value := time.Now().UTC().Add(expiry)
			expires = &value
		}
		seenDomains := make(map[string]struct{}, len(domains))
		for i, hostname := range domains {
			hostname, err := api.NormalizeHostname(strings.TrimSpace(hostname))
			if err != nil {
				return localArgumentError("--domain takes a full host name, such as app.example.com")
			}
			if _, exists := seenDomains[hostname]; exists {
				return localArgumentError("--domain names the same host twice")
			}
			seenDomains[hostname] = struct{}{}
			domains[i] = hostname
		}
		sort.Strings(domains)
		client, ctx, err := tunnelClient(command)
		if err != nil {
			return err
		}
		if err := checkTunnelDomains(ctx, client, domains); err != nil {
			return err
		}
		if device != "" && scheme == "https" {
			if pin, err = devicePin(command, device); err != nil {
				return err
			}
		}
		var progress io.Writer = command.ErrOrStderr()
		if jsonOutputRequested(command) {
			progress = io.Discard
		}
		creating := hostruntimecmd.StartStep(ctx, progress, "Creating tunnel... Ctrl+C to cancel.", false)
		defer creating.End(false)
		if service != nil { // the server knows the address; until then the checks above saw the service's port on this machine
			address, origin = service.ID+":"+strconv.Itoa(service.Port)+pin, serviceRef
		}
		requestDigest, err := tunnelCreateRequestDigest(name, mode, scheme, address, udpAddress, subdomain, hostHeader, expiry, domains, allowed, region)
		if err != nil {
			return err
		}
		routeCount := 1
		if udpAddress != "" {
			routeCount = 2
		}
		workflow, err := tunnelDependenciesOf(ctx).beginWorkflow(ctx, tunnelCreateWorkflowRequest{Name: name, RequestDigest: requestDigest, DomainCount: len(domains), ExpiresAt: expires})
		if err != nil {
			return fmt.Errorf("begin tunnel create recovery workflow: %w", err)
		}
		defer func() {
			if closeErr := workflow.Close(); closeErr != nil {
				if runErr == nil {
					runErr = closeErr
				} else {
					runErr = errors.Join(runErr, closeErr)
				}
			}
		}()
		journal := workflow.Snapshot()
		hadTunnel := journal.TunnelID != ""
		expires = journal.ExpiresAt
		originInput := api.TunnelOriginInput{Scheme: scheme, Address: address, AcknowledgeAbuseRisk: acknowledged}
		if hostHeader != "" {
			preserve := false
			originInput.PreserveHost, originInput.HostOverride = &preserve, &hostHeader
		}
		if service != nil {
			originInput.Address, originInput.TLSPin = "", pin
		}
		var udpOrigin *api.TunnelOriginInput
		if udpAddress != "" {
			originInput.AcknowledgeAbuseRisk = false
			udpOrigin = &api.TunnelOriginInput{Scheme: "udp", Address: udpAddress, AcknowledgeAbuseRisk: acknowledged}
		}
		out, err := retryTunnelRead(ctx, func() (api.TunnelMutation, error) {
			return client.CreateTunnelV1(ctx, api.TunnelCreateInput{Name: name, Subdomain: subdomain, AccessMode: mode, Origin: originInput, UDPOrigin: udpOrigin, ExpiresAt: expires, Region: region, Service: service}, journal.TunnelKey)
		})
		if err != nil {
			var apiErr *api.APIError
			if !hadTunnel && errors.As(err, &apiErr) && apiErr.Code == "tunnel_name_conflict" {
				existing, lookupErr := findTunnelByExactName(ctx, client, name)
				if lookupErr == nil {
					if completeErr := workflow.Complete(ctx); completeErr != nil {
						return completeErr
					}
					return &TunnelCreateExistingError{TunnelID: existing.ID, Name: existing.Name, RecoveryCommand: "pb tunnel show " + existing.ID, Cause: err}
				}
			}
			return err
		}
		if hadTunnel {
			if out.Tunnel.ID != journal.TunnelID {
				return api.ErrUnsafeTunnelResponse
			}
			// Completed mutations return the canonical tunnel, while running
			// mutations return their operation. Recover the recorded operation
			// without relying on a replay flag that is not part of the wire API.
			if out.Operation.ID == "" && journal.OperationID != "" {
				out.Operation, err = retryTunnelRead(ctx, func() (api.TunnelOperation, error) {
					return client.GetTunnelOperationV1(ctx, journal.OperationID)
				})
				if err != nil {
					return tunnelCreateJournalError(out.Tunnel.ID, "recovering tunnel operation", "pb tunnel show "+out.Tunnel.ID, err)
				}
			}
			// With no operation in the reply or the journal, the create finished before its operation was
			// recorded and the canonical tunnel is the result.
			if out.Operation.ID != "" && (journal.OperationID != "" && out.Operation.ID != journal.OperationID || out.Operation.ResourceKind != "tunnel" || out.Operation.ResourceID != journal.TunnelID) {
				return api.ErrUnsafeTunnelResponse
			}
			out.Replayed = true
		}
		if out.Tunnel.Name != name {
			return api.ErrUnsafeTunnelResponse
		}
		if err := workflow.RecordTunnel(ctx, out.Tunnel.ID, out.Operation.ID); err != nil {
			return tunnelCreateJournalError(out.Tunnel.ID, "recording tunnel creation", "pb tunnel show "+out.Tunnel.ID, err)
		}
		result := tunnelCreateOutput{AllowedViewers: allowed, Schema: api.TunnelV1Schema, Kind: "tunnel_create", Tunnel: out.Tunnel, Operation: out.Operation, Domains: make([]tunnelCreateDomainOutput, 0, len(domains)), Replayed: out.Replayed, Changed: out.Changed}
		if len(domains) > 0 || len(allowed) > 0 || scheme == "tcp" || scheme == "udp" || out.Tunnel.StableEndpoint == "" {
			routes, listErr := retryTunnelRead(ctx, func() (api.TunnelRoutePage, error) {
				return client.ListTunnelRoutesV1(ctx, out.Tunnel.ID, "", routeCount)
			})
			if listErr != nil || len(routes.Items) != routeCount {
				if listErr == nil {
					listErr = errors.New("initial route was not returned")
				}
				return tunnelCreateDomainError(out.Tunnel.ID, strings.Join(domains, ","), "default", "route resolution", listErr)
			}
			if routeCount == 2 { // the TCP route first, whatever order they came in
				sort.Slice(routes.Items, func(i, j int) bool { return routes.Items[i].Protocol < routes.Items[j].Protocol })
				result.UDPRoute = &routes.Items[1]
				if routes.Items[0].Protocol != "tcp" || result.UDPRoute.Protocol != "udp" || result.UDPRoute.PublicUDPPort != routes.Items[0].PublicTCPPort {
					return api.ErrUnsafeTunnelResponse
				}
			}
			result.Route = &routes.Items[0]
			if scheme == "udp" && result.Route.PublicUDPPort == 0 || scheme == "tcp" && (out.Tunnel.AccessMode == "public" && (result.Route.Protocol != "tcp" || result.Route.PublicTCPPort == 0) || out.Tunnel.AccessMode == "private" && result.Route.Protocol != "tcp_private") {
				return api.ErrUnsafeTunnelResponse
			}
			if len(allowed) > 0 {
				if err := saveViewerAllowList(ctx, client, out.Tunnel.ID, allowed); err != nil {
					return &TunnelCreateChangedError{TunnelID: out.Tunnel.ID, Stage: tunnelViewerAllowStage, Outcome: "failed", RecoveryCommand: "pb tunnel show " + out.Tunnel.ID, Cause: err}
				}
			}
			journal = workflow.Snapshot()
			for index, hostname := range domains {
				routeID := routes.Items[0].ID
				domainState := journal.Domains[index]
				var domain api.TunnelDomainMutation
				var domainErr error
				if domainState.ID != "" {
					domain.Domain, domainErr = retryTunnelRead(ctx, func() (api.TunnelDomain, error) {
						return client.GetTunnelDomainV1(ctx, out.Tunnel.ID, domainState.ID)
					})
					domain.Replayed = true
				} else {
					domain, domainErr = retryTunnelRead(ctx, func() (api.TunnelDomainMutation, error) {
						return client.CreateTunnelDomainV1(ctx, out.Tunnel.ID, domainState.Key, api.TunnelDomainInput{Hostname: hostname, RouteID: routeID})
					})
				}
				if domainErr != nil {
					return tunnelCreateDomainError(out.Tunnel.ID, hostname, routeID, "addition", domainErr)
				}
				if domainState.ID != "" && domain.Domain.ID != domainState.ID {
					return api.ErrUnsafeTunnelResponse
				}
				if domain.Domain.TunnelID != out.Tunnel.ID || domain.Domain.RouteID != routeID || domain.Domain.Hostname != hostname {
					return api.ErrUnsafeTunnelResponse
				}
				if err := workflow.RecordDomain(ctx, index, domain.Domain.ID); err != nil {
					return tunnelCreateJournalError(out.Tunnel.ID, "recording custom domain "+hostname, fmt.Sprintf("pb tunnel domain add %s %s --route %s", out.Tunnel.ID, hostname, routeID), err)
				}
				result.Domains = append(result.Domains, tunnelCreateDomainOutput{Domain: domain.Domain, Operation: domain.Operation, Replayed: domain.Replayed, Changed: domain.Changed})
			}
		}

		// A self-hosted tunnel has no usable public URL until it serves a hostname under a verified
		// workspace domain (verified hostnames are bound already verified).
		if out.Tunnel.StableEndpoint == "" {
			refreshed, refreshErr := retryTunnelRead(ctx, func() (api.Tunnel, error) {
				return client.GetTunnelV1(ctx, out.Tunnel.ID)
			})
			if refreshErr != nil {
				return tunnelCreateJournalError(out.Tunnel.ID, "refreshing the verified customer endpoint", "pb tunnel show "+out.Tunnel.ID, refreshErr)
			}
			if refreshed.ID != out.Tunnel.ID || refreshed.Name != out.Tunnel.Name {
				return api.ErrUnsafeTunnelResponse
			}
			out.Tunnel, result.Tunnel = refreshed, refreshed
			if refreshed.StableEndpoint == "" {
				result.Pending = true
				result.Recovery = tunnelCreatePendingRecovery(result)
				creating.End(true)
				if err := tunnelOutput(command, result, tunnelCreateHumanOutput(result, origin)); err != nil {
					return err
				}
				return nil // The endpoint projection may lag DNS verification.
			}
		}
		journal = workflow.Snapshot()
		out.Operation, err = waitForTunnelOperation(command, client, out.Operation)
		if err != nil {
			return tunnelCreateJournalError(out.Tunnel.ID, "tunnel readiness", "pb tunnel status "+out.Tunnel.ID, err)
		}
		for index, domain := range result.Domains {
			if domain.Operation.ID == "" {
				domain.Domain, err = waitForCreatedTunnelDomain(command, client, domain.Domain)
			} else {
				domain.Operation, err = waitForTunnelOperation(command, client, domain.Operation)
			}
			if err != nil {
				return tunnelCreateDomainError(out.Tunnel.ID, domain.Domain.Hostname, domain.Domain.RouteID, "readiness wait", err)
			}
			result.Domains[index] = domain
		}
		result.Tunnel, result.Operation = out.Tunnel, out.Operation
		creating.End(true)
		if err := tunnelOutput(command, result, tunnelCreateHumanOutput(result, origin)); err != nil {
			return err
		}
		if err := workflow.Complete(ctx); err != nil {
			return tunnelCreateJournalError(out.Tunnel.ID, "cleaning up the local create journal", "pb tunnel status "+out.Tunnel.ID, err)
		}
		return nil
	})
	command.Args = commandArgs(tunnelCreateNameArgs) // the second argument may be a URL, which other tunnel commands refuse as a name
	addLinkFlags(command)
	command.Flags().Int("port", 0, "local port of the web app to serve (or use --from)")
	command.Flags().Int("tcp", 0, "local port to serve as raw TCP, such as a database's")
	command.Flags().Int("udp", 0, "local UDP port to serve, such as a game server's; with --tcp, both at one address and port")
	addRegionFlag(command)
	command.Flags().String("from", "", "origin URL: http, https, h2c, tcp, udp or unix (instead of --port)")
	command.Flags().String("tls-pin", "", "with --service over https: trust exactly this certificate of the device (sha256:<hex>), instead of being asked")
	command.Flags().String("service", "", "an app or device this machine publishes, instead of a local port: name, name:port, or tcp://name:port; private unless you say otherwise")
	command.Flags().String("subdomain", "", "web apps: the name the address starts with, instead of a random one")
	addYesFlag(command)
	tunnelMutationWaitFlags(command)
	tunnelJSONFlag(command)
	return command
}

// Recorded domains resume from their canonical state; completed mutation
// responses carry the resource rather than an operation or a replay flag.
func waitForCreatedTunnelDomain(command *cobra.Command, client *api.Client, initial api.TunnelDomain) (api.TunnelDomain, error) {
	wait, _ := command.Flags().GetBool("wait")
	if !wait || initial.State == "ready" {
		return initial, nil
	}
	return pollTunnelUntil(command, initial.ID, initial, func(current api.TunnelDomain) (bool, error) {
		switch current.State {
		case "ready":
			return true, nil
		case "conflict", "dns_error", "tls_error", "expired", "quarantined":
			return false, fmt.Errorf("Custom domain is %s. Check its DNS records with `pb domain show <domain>`, or list tunnel hostnames with `pb tunnel domain list <tunnel>`.", current.State)
		}
		return false, nil
	}, func(ctx context.Context) (api.TunnelDomain, error) {
		next, err := client.GetTunnelDomainV1(ctx, initial.TunnelID, initial.ID)
		if err == nil && (next.ID != initial.ID || next.RouteID != initial.RouteID || next.Hostname != initial.Hostname) {
			return api.TunnelDomain{}, api.ErrUnsafeTunnelResponse
		}
		return next, err
	})
}

func tunnelCreatePendingRecovery(result tunnelCreateOutput) string {
	if result.Route != nil && publicRoutePort(*result.Route) != "" {
		return "`pb tunnel show " + result.Tunnel.ID + "` has the address once there is one."
	}
	if len(result.Domains) == 0 {
		if result.Route != nil {
			return fmt.Sprintf("A self-hosted tunnel is served at your own hostname: `pb tunnel domain add %s HOSTNAME --route %s` with a name under a verified domain (`pb domain list`), then run the same `pb tunnel create` command again.", result.Tunnel.ID, result.Route.ID)
		}
		return "A self-hosted tunnel is served at your own hostname: add one with `pb tunnel domain add` under a verified domain (`pb domain list`), then run the same `pb tunnel create` command again."
	}
	return "Rerun this same `pb tunnel create` command when the public endpoint is ready."
}

func tunnelCreateRequestDigest(name, mode, scheme, address, udpAddress, subdomain, hostHeader string, duration time.Duration, domains, allowed []string, region string) (string, error) {
	// A create without an allow list keeps the digest it had before the list existed.
	allow := append([]string(nil), allowed...)
	sort.Strings(allow)
	request := struct {
		Schema        string   `json:"schema"`
		Name          string   `json:"name"`
		AccessMode    string   `json:"access_mode"`
		OriginScheme  string   `json:"origin_scheme"`
		OriginAddress string   `json:"origin_address"`
		UDPAddress    string   `json:"udp_address,omitempty"`
		Subdomain     string   `json:"subdomain,omitempty"`
		HostHeader    string   `json:"host_header,omitempty"`
		DurationNanos int64    `json:"duration_nanos"`
		Domains       []string `json:"domains"`
		Allow         []string `json:"allow,omitempty"`
		Region        string   `json:"region,omitempty"`
	}{"paperboat.tunnel-create-request/v1", name, mode, scheme, address, udpAddress, subdomain, hostHeader, int64(duration), append([]string(nil), domains...), allow, region}
	body, err := json.Marshal(request)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(body)
	return hex.EncodeToString(digest[:]), nil
}
