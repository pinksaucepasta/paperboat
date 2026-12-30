package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/tunnelrouterules"
	"github.com/spf13/cobra"
)

func tunnelRouteCommand() *cobra.Command {
	root := tunnelCommand("route", "Manage tunnel routes", cobra.NoArgs, nil)
	root.AddCommand(routeListCommand(), routeAddCommand(), routeUpdateCommand(), routeRemoveCommand())
	return root
}

func routeListCommand() *cobra.Command {
	command := tunnelCommand("list <tunnel>", "List tunnel routes", cobra.ExactArgs(1), func(command *cobra.Command, args []string) error {
		cursor, limit, e := tunnelPageFlags(command)
		if e != nil {
			return e
		}
		c, ctx, e := tunnelClient(command)
		if e != nil {
			return e
		}
		tunnelID, e := tunnelDependenciesOf(ctx).resolve(ctx, c, args[0])
		if e != nil {
			return e
		}
		out, e := retryTunnelRead(ctx, func() (api.TunnelRoutePage, error) {
			return c.ListTunnelRoutesV1(ctx, tunnelID, cursor, limit)
		})
		if e != nil {
			return e
		}
		if jsonOutput, _ := command.Flags().GetBool("json"); jsonOutput {
			return tunnelOutput(command, out, "")
		}
		for _, route := range out.Items {
			match := route.HostMatch.Type
			if route.HostMatch.Hostname != "" {
				match = route.HostMatch.Hostname
			}
			if route.PathPrefix != nil {
				match += *route.PathPrefix
			}
			endpoint := match
			if port := publicRoutePort(route); port != "" {
				endpoint = portEndpoint(route, port)
			}
			if _, err := fmt.Fprintf(command.OutOrStdout(), "%s\t%s\t%s\t%s\t%s://%s\t%s\n", route.ID, route.Name, route.Protocol, endpoint, route.Origin.Scheme, route.Origin.Address, route.DesiredState); err != nil {
				return err
			}
		}
		return writeInventoryContinuation(command, args, out.NextCursor, limit)
	})
	tunnelPageFlag(command)
	tunnelJSONFlag(command)
	return command
}

func routeAddCommand() *cobra.Command {
	command := tunnelCommand("add <tunnel>", "Add a tunnel route", cobra.ExactArgs(1), func(command *cobra.Command, args []string) error {
		name, _ := command.Flags().GetString("name")
		protocol, _ := command.Flags().GetString("protocol")
		host, _ := command.Flags().GetString("domain")
		if !validTunnelCLIName(name, 80) {
			return errors.New("route name is invalid")
		}
		originValue, device, e := routeTarget(command)
		if e != nil {
			return e
		}
		scheme, address := originValue.Scheme, cmp.Or(device, originValue.Address)
		if scheme == "udp" && !command.Flags().Changed("protocol") {
			protocol = "udp"
		}
		if protocol != "http" && protocol != "tcp" && protocol != "udp" && protocol != "tls" && protocol != "tcp_private" {
			return errors.New("protocol must be http, tcp, udp, tls, or tcp_private")
		}
		if (protocol == "udp") != (scheme == "udp") {
			return errors.New("a udp route takes a udp:// origin, and only a udp route does")
		}
		if protocol == "udp" && command.Flags().Changed("path") {
			return errors.New("a udp route has no --path")
		}
		proxyProtocol, e := proxyProtocolFlag(command, protocol)
		if e != nil {
			return e
		}
		region, e := regionFlag(command, protocol)
		if e != nil {
			return e
		}
		pathPrefix, _ := command.Flags().GetString("path")
		var pathValue *string
		if pathPrefix != "" {
			var pathErr error
			pathPrefix, pathErr = normalizeTunnelCLIPathPrefix(pathPrefix)
			if pathErr != nil {
				return pathErr
			}
			pathValue = &pathPrefix
		}
		priority, _ := command.Flags().GetInt32("priority")
		connectTimeout, _ := command.Flags().GetDuration("connect-timeout")
		idleTimeout, _ := command.Flags().GetDuration("idle-timeout")
		maxStreams, _ := command.Flags().GetInt32("max-streams")
		if priority < 0 || priority > 1000000 {
			return errors.New("priority must be between 0 and 1000000")
		}
		if connectTimeout < 100*time.Millisecond || connectTimeout > 120*time.Second {
			return errors.New("connect-timeout must be between 100ms and 2m")
		}
		if idleTimeout < time.Second || idleTimeout > time.Hour {
			return errors.New("idle-timeout must be between 1s and 1h")
		}
		if maxStreams < 0 || maxStreams > 10000 {
			return errors.New("max-streams must be between 0 (no limit) and 10000")
		}
		key, e := tunnelKey(command.Context())
		if e != nil {
			return e
		}
		hostMatch := api.TunnelRouteHostMatch{Type: "catch_all"}
		if host != "" {
			if hostMatch, e = tunnelHostMatch(host); e != nil {
				return e
			}
		}
		if protocol == "tcp_private" && (host != "" || pathValue != nil || scheme != "tcp") {
			return errors.New("tcp_private routes require tcp:// origin without domain or path matching")
		}
		if (protocol == "tcp" || protocol == "tls") && (pathValue != nil || scheme != "tcp") {
			return errors.New("public tcp and tls routes require a tcp:// origin and have no --path")
		}
		if (protocol == "tcp" || protocol == "udp") && host != "" {
			return errors.New("--domain is for websites; a tcp or udp route is at its region's address and port")
		}
		if protocol == "tls" && strings.HasPrefix(host, "*.") {
			return errors.New("a tls route takes one full hostname as its --domain")
		}
		domain := hostMatch.Hostname // bound to the route once it exists: only then is the route served there
		if protocol == "http" && scheme == "tcp" {
			return errors.New("HTTP routes cannot target a tcp origin")
		}
		preserveHost, _ := command.Flags().GetBool("preserve-host")
		originValue.PreserveHost = preserveHost && scheme != "tcp" && scheme != "udp" // a raw TCP or UDP origin has no Host header
		if originValue.AcknowledgeAbuseRisk, e = confirmAbusedUDP(command, scheme, address); e != nil {
			return e
		}
		if scheme == "https" {
			originValue.TLS = &api.TunnelRouteTLS{Verification: "system"}
		}
		originValue, e = routeOriginFlags(command, originValue, address, device)
		if e != nil {
			return e
		}
		var routeRules *tunnelrouterules.Rules
		if tunnelRouteRuleFlagsChanged(command) {
			if protocol != "http" {
				return errors.New("rewrite rules (--request-header, --response-header, --rewrite-path, --redirect) apply to http routes only")
			}
			applied, ruleErr := applyTunnelRouteRuleFlags(command, nil)
			if ruleErr != nil {
				return ruleErr
			}
			routeRules = &applied
		}
		c, ctx, e := tunnelClient(command)
		if e != nil {
			return e
		}
		tunnelID, e := tunnelDependenciesOf(ctx).resolve(ctx, c, args[0])
		if e != nil {
			return e
		}
		// Public routes answer on the tunnel's own hostname unless --domain names
		// another; the edge cannot serve a public catch-all. Private HTTP routes
		// keep catch_all.
		if protocol == "tcp" || protocol == "udp" || protocol == "tls" {
			// The server names the tunnel's managed hostname; a self-hosted-only account has no customer URL to copy it from.
			hostMatch = api.TunnelRouteHostMatch{Type: "managed_exact"}
		}
		if protocol == "http" {
			tunnel, getErr := c.GetTunnelV1(ctx, tunnelID)
			if getErr != nil {
				return getErr
			}
			if host != "" {
				if hostMatch, e = nameOfTunnel(tunnel.StableEndpoint, hostMatch); e != nil {
					return e
				}
				if hostMatch.Type == "managed_exact" {
					domain = ""
				}
			} else if tunnel.AccessMode == "public" {
				if tunnel.StableEndpoint == "" {
					return fmt.Errorf("public HTTP routes require a verified customer domain; list routes with `pb tunnel route list %s`, add a domain with `pb tunnel domain add %s HOSTNAME --route ROUTE_ID`, then retry", tunnelID, tunnelID)
				}
				hostMatch = api.TunnelRouteHostMatch{Type: "managed_exact"}
			}
		}
		out, e := retryTunnelRead(ctx, func() (api.TunnelRouteMutation, error) {
			return c.CreateTunnelRouteV1(ctx, tunnelID, key, api.TunnelRouteInput{Name: name, Protocol: protocol, HostMatch: hostMatch, PathPrefix: pathValue, Origin: originValue, RewriteRules: routeRules, Priority: priority, ConnectTimeoutMS: int32(connectTimeout / time.Millisecond), IdleTimeoutMS: int32(idleTimeout / time.Millisecond), MaxConcurrentStreams: maxStreams, ProxyProtocol: proxyProtocol, Region: region})
		})
		if e != nil {
			return e
		}
		out.Operation, e = waitForTunnelOperation(command, c, out.Operation)
		if e != nil {
			return e
		}
		text := fmt.Sprintf("Created route %s; status: %s", out.Route.ID, tunnelOperationHuman(out.Operation))
		port := publicRoutePort(out.Route)
		if port != "" && out.Route.HostMatch.Hostname != "" {
			text += "\nAddress: " + net.JoinHostPort(out.Route.HostMatch.Hostname, port)
		}
		if host != "" && domain == "" {
			text += "\nAt: https://" + hostMatch.Hostname
		}
		if domain != "" {
			bound, e := bindRouteDomain(ctx, command, c, tunnelID, out.Route.ID, domain)
			if e != nil {
				return e
			}
			at := "At"
			if protocol == "tls" {
				at = "Also at"
			}
			text += "\n" + at + ": " + tunnelDomainText(bound)
		}
		return tunnelOutput(command, out, text)
	})
	command.Flags().String("name", "", "route name (required)")
	_ = command.MarkFlagRequired("name")
	command.Flags().String("to", "", "origin URL the route forwards to")
	addRouteServiceFlag(command)
	command.Flags().String("domain", "", "exact hostname or one-label wildcard match")
	command.Flags().String("path", "", "HTTP path prefix, optionally ending in *")
	command.Flags().String("protocol", "http", "route protocol (http, tcp, udp, tls passthrough, or tcp_private)")
	addProxyProtocolFlag(command)
	addRegionFlag(command)
	addYesFlag(command)
	tunnelRouteOriginFlags(command, true)
	tunnelRouteRuleFlags(command, false)
	command.Flags().Int32("priority", 0, "route priority")
	command.Flags().Duration("connect-timeout", 10*time.Second, "origin connect timeout")
	command.Flags().Duration("idle-timeout", 5*time.Minute, "stream idle timeout")
	command.Flags().Int32("max-streams", 0, "maximum concurrent streams (0: no limit)")
	tunnelMutationWaitFlags(command)
	tunnelJSONFlag(command)
	return command
}

func addRouteServiceFlag(command *cobra.Command) {
	command.Flags().String("service", "", "an app or device the tunnel's machine publishes, instead of --to: name, name:port, or https://name:port")
}

func routeUpdateCommand() *cobra.Command {
	command := tunnelCommand("update <tunnel> <route>", "Update a tunnel route", cobra.ExactArgs(2), func(command *cobra.Command, args []string) error {
		var patch api.TunnelRoutePatch
		changed := false
		originTargetChanged := false
		var requested api.TunnelRouteOrigin
		var device string
		if command.Flags().Changed("name") {
			v, _ := command.Flags().GetString("name")
			if !validTunnelCLIName(v, 80) {
				return errors.New("route name is invalid")
			}
			patch.Name = &v
			changed = true
		}
		if command.Flags().Changed("to") || command.Flags().Changed("service") {
			var err error
			if requested, device, err = routeTarget(command); err != nil {
				return err
			}
			originTargetChanged = true
			changed = true
		}
		if command.Flags().Changed("protocol") {
			v, _ := command.Flags().GetString("protocol")
			if v != "http" && v != "tcp_private" {
				return errors.New("protocol must be http or tcp_private")
			}
			patch.Protocol = &v
			changed = true
		}
		if command.Flags().Changed("domain") {
			v, _ := command.Flags().GetString("domain")
			match := api.TunnelRouteHostMatch{Type: "catch_all"}
			if v != "" {
				var err error
				if match, err = tunnelHostMatch(v); err != nil {
					return err
				}
			}
			patch.HostMatch = &match
			changed = true
		}
		if command.Flags().Changed("path") {
			v, _ := command.Flags().GetString("path")
			var pathErr error
			v, pathErr = normalizeTunnelCLIPathPrefix(v)
			if pathErr != nil {
				return pathErr
			}
			patch.PathPrefix = &v
			patch.PathPrefixSet = true
			changed = true
		}
		clearPath, _ := command.Flags().GetBool("clear-path")
		if clearPath {
			if command.Flags().Changed("path") {
				return errors.New("--path and --clear-path cannot be combined")
			}
			patch.PathPrefix = nil
			patch.PathPrefixSet = true
			changed = true
		}
		if command.Flags().Changed("priority") {
			v, _ := command.Flags().GetInt32("priority")
			if v < 0 || v > 1000000 {
				return errors.New("priority must be between 0 and 1000000")
			}
			patch.Priority = &v
			changed = true
		}
		if command.Flags().Changed("connect-timeout") {
			v, _ := command.Flags().GetDuration("connect-timeout")
			if v < 100*time.Millisecond || v > 120*time.Second {
				return errors.New("connect-timeout must be between 100ms and 2m")
			}
			ms := int32(v / time.Millisecond)
			patch.ConnectTimeoutMS = &ms
			changed = true
		}
		if command.Flags().Changed("idle-timeout") {
			v, _ := command.Flags().GetDuration("idle-timeout")
			if v < time.Second || v > time.Hour {
				return errors.New("idle-timeout must be between 1s and 1h")
			}
			ms := int32(v / time.Millisecond)
			patch.IdleTimeoutMS = &ms
			changed = true
		}
		if command.Flags().Changed("max-streams") {
			v, _ := command.Flags().GetInt32("max-streams")
			if v < 0 || v > 10000 {
				return errors.New("max-streams must be between 0 (no limit) and 10000")
			}
			patch.MaxConcurrentStreams = &v
			changed = true
		}
		enable, _ := command.Flags().GetBool("enable")
		disable, _ := command.Flags().GetBool("disable")
		if enable && disable {
			return errors.New("--enable and --disable cannot be combined")
		}
		if enable || disable {
			state := "active"
			if disable {
				state = "disabled"
			}
			patch.DesiredState = &state
			changed = true
		}
		if tunnelRouteOriginFlagsChanged(command) || tunnelRouteRuleFlagsChanged(command) || command.Flags().Changed("proxy-protocol") {
			changed = true
		}
		if !changed {
			return errors.New("at least one update flag is required")
		}
		c, ctx, e := tunnelClient(command)
		if e != nil {
			return e
		}
		tunnelID, e := tunnelDependenciesOf(ctx).resolve(ctx, c, args[0])
		if e != nil {
			return e
		}
		current, e := resolveTunnelRoute(ctx, c, tunnelID, args[1])
		if e != nil {
			return e
		}
		if patch.HostMatch != nil && patch.HostMatch.Hostname != "" {
			tunnel, getErr := c.GetTunnelV1(ctx, tunnelID)
			if getErr != nil {
				return getErr
			}
			match, matchErr := nameOfTunnel(tunnel.StableEndpoint, *patch.HostMatch)
			if matchErr != nil {
				return matchErr
			}
			patch.HostMatch = &match
		}
		if originTargetChanged || tunnelRouteOriginFlagsChanged(command) {
			origin := current.Origin
			if originTargetChanged {
				origin.Scheme, origin.Address, origin.Service = requested.Scheme, requested.Address, requested.Service
				if (origin.Scheme == "udp") != (current.Protocol == "udp") {
					return errors.New("a udp route takes a udp:// origin, and only a udp route does")
				}
				if origin.Address != current.Origin.Address {
					if origin.AcknowledgeAbuseRisk, e = confirmAbusedUDP(command, origin.Scheme, origin.Address); e != nil {
						return e
					}
				}
			}
			address := cmp.Or(device, origin.Address)
			if device == "" && command.Flags().Changed("tls-verification") {
				if address, e = routeOriginAddress(ctx, c, origin); e != nil {
					return e
				}
			}
			origin, e = routeOriginFlags(command, origin, address, device)
			if e != nil {
				return e
			}
			patch.Origin = &origin
		}
		if command.Flags().Changed("proxy-protocol") {
			proxyProtocol, flagErr := proxyProtocolFlag(command, current.Protocol)
			if flagErr != nil {
				return flagErr
			}
			patch.ProxyProtocol = &proxyProtocol
		}
		if tunnelRouteRuleFlagsChanged(command) {
			applied, ruleErr := applyTunnelRouteRuleFlags(command, current.RewriteRules)
			if ruleErr != nil {
				return ruleErr
			}
			if !applied.Empty() && current.Protocol != "http" && (patch.Protocol == nil || *patch.Protocol != "http") {
				return errors.New("rewrite rules apply to http routes only")
			}
			patch.RewriteRules, patch.RewriteRulesSet = &applied, true
		}
		effectiveProtocol, effectiveOrigin, effectiveMatch, effectivePath := current.Protocol, current.Origin, current.HostMatch, current.PathPrefix
		if patch.Protocol != nil {
			effectiveProtocol = *patch.Protocol
		}
		if patch.Origin != nil {
			effectiveOrigin = *patch.Origin
		}
		if patch.HostMatch != nil {
			effectiveMatch = *patch.HostMatch
		}
		if patch.PathPrefix != nil {
			effectivePath = patch.PathPrefix
		} else if patch.PathPrefixSet {
			effectivePath = nil
		}
		if effectiveProtocol == "tcp_private" && (effectiveOrigin.Scheme != "tcp" || effectiveMatch.Type != "catch_all" || effectivePath != nil) {
			return errors.New("tcp_private routes require tcp:// origin without domain or path matching")
		}
		if effectiveProtocol == "http" && effectiveOrigin.Scheme == "tcp" {
			return errors.New("HTTP routes cannot target a tcp origin")
		}
		key, e := tunnelKey(ctx)
		if e != nil {
			return e
		}
		out, e := retryTunnelRead(ctx, func() (api.TunnelRouteMutation, error) {
			return c.PatchTunnelRouteV1(ctx, tunnelID, current.ID, current.ETag, key, patch)
		})
		if e != nil {
			return e
		}
		out.Operation, e = waitForTunnelOperation(command, c, out.Operation)
		if e != nil {
			return e
		}
		if out.Route.Schema == "" {
			out.Route, e = retryTunnelRead(ctx, func() (api.TunnelRoute, error) {
				return c.GetTunnelRouteV1(ctx, tunnelID, current.ID)
			})
			if e != nil {
				return fmt.Errorf("read completed route update: %w", e)
			}
		}
		text := fmt.Sprintf("Updated route %s; status: %s", out.Route.ID, tunnelOperationHuman(out.Operation))
		if patch.HostMatch != nil && patch.HostMatch.Type == "managed_exact" {
			text += "\nAt: https://" + patch.HostMatch.Hostname
		} else if patch.HostMatch != nil && patch.HostMatch.Hostname != "" {
			bound, e := bindRouteDomain(ctx, command, c, tunnelID, current.ID, patch.HostMatch.Hostname)
			if e != nil {
				return e
			}
			text += "\nAt: " + tunnelDomainText(bound)
			if old := current.HostMatch; (old.Type == "exact" || old.Type == "one_label_wildcard") && old.Hostname != patch.HostMatch.Hostname {
				text += fmt.Sprintf("\n%s stays with the tunnel; to stop serving it: pb tunnel domain remove %s %s", old.Hostname, tunnelID, old.Hostname)
			}
		}
		return tunnelOutput(command, out, text)
	})
	command.Flags().String("name", "", "new route name")
	command.Flags().String("to", "", "new origin URL")
	addRouteServiceFlag(command)
	command.Flags().String("protocol", "", "new route protocol (http or tcp_private)")
	command.Flags().String("domain", "", "new exact hostname, wildcard, or empty catch-all")
	addProxyProtocolFlag(command)
	addYesFlag(command)
	command.Flags().String("path", "", "new HTTP path prefix")
	command.Flags().Bool("clear-path", false, "remove the HTTP path prefix")
	command.Flags().Int32("priority", 0, "new route priority")
	command.Flags().Duration("connect-timeout", 0, "new origin connect timeout")
	command.Flags().Duration("idle-timeout", 0, "new stream idle timeout")
	command.Flags().Int32("max-streams", 0, "new maximum concurrent streams (0: no limit)")
	command.Flags().Bool("enable", false, "enable the route")
	command.Flags().Bool("disable", false, "disable the route")
	tunnelRouteOriginFlags(command, true)
	tunnelRouteRuleFlags(command, true)
	tunnelMutationWaitFlags(command)
	tunnelJSONFlag(command)
	return command
}

func routeRemoveCommand() *cobra.Command {
	command := tunnelCommand("remove <tunnel> <route>", "Remove a tunnel route", cobra.ExactArgs(2), func(command *cobra.Command, args []string) error {
		c, ctx, e := tunnelClient(command)
		if e != nil {
			return e
		}
		tunnelID, e := tunnelDependenciesOf(ctx).resolve(ctx, c, args[0])
		if e != nil {
			return e
		}
		current, e := resolveTunnelRoute(ctx, c, tunnelID, args[1])
		if e != nil {
			return e
		}
		if e := confirmMutation(command, "tunnel-route-remove:"+tunnelID+":"+current.ID+":"+current.ETag, fmt.Sprintf("Remove route %s from tunnel %s? Matching traffic will stop; the tunnel and domains remain.", current.ID, tunnelID)); e != nil {
			return e
		}
		key, e := tunnelKey(ctx)
		if e != nil {
			return e
		}
		out, e := retryTunnelRead(ctx, func() (api.TunnelRouteMutation, error) {
			return c.DeleteTunnelRouteV1(ctx, tunnelID, current.ID, current.ETag, key)
		})
		if e != nil {
			return e
		}
		out.Operation, e = waitForTunnelOperation(command, c, out.Operation)
		if e != nil {
			return e
		}
		return tunnelOutput(command, out, fmt.Sprintf("Removed route %s; the tunnel is preserved; status: %s", out.Route.ID, tunnelOperationHuman(out.Operation)))
	})
	addYesFlag(command)
	tunnelMutationWaitFlags(command)
	tunnelJSONFlag(command)
	return command
}

// bindRouteDomain binds a hostname to a route, as pb tunnel domain add does. A name the tunnel already holds through
// another route (a second path on it) needs no second binding.
func bindRouteDomain(ctx context.Context, command *cobra.Command, c *api.Client, tunnelID, routeID, hostname string) (api.TunnelDomain, error) {
	key, err := tunnelKey(ctx)
	if err != nil {
		return api.TunnelDomain{}, err
	}
	out, err := retryTunnelRead(ctx, func() (api.TunnelDomainMutation, error) {
		return c.CreateTunnelDomainV1(ctx, tunnelID, key, api.TunnelDomainInput{Hostname: hostname, RouteID: routeID})
	})
	if refused := (*api.APIError)(nil); errors.As(err, &refused) && refused.Code == "domain_conflict" {
		if held, heldErr := resolveTunnelDomain(ctx, c, tunnelID, hostname); heldErr == nil {
			return held, nil
		}
	}
	if err == nil {
		_, err = waitForTunnelOperation(command, c, out.Operation)
	}
	if err != nil {
		return api.TunnelDomain{}, tunnelCreateDomainError(tunnelID, hostname, routeID, "addition", err)
	}
	return out.Domain, nil
}

// tunnelHostMatch is the rule for one host name, or for the names one label below it (*.example.com).
func tunnelHostMatch(raw string) (api.TunnelRouteHostMatch, error) {
	host, err := api.NormalizeHostname(raw)
	if err != nil {
		return api.TunnelRouteHostMatch{}, err
	}
	if strings.HasPrefix(host, "*.") {
		one := 1
		return api.TunnelRouteHostMatch{Type: "one_label_wildcard", Hostname: host, WildcardLabels: &one}, nil
	}
	return api.TunnelRouteHostMatch{Type: "exact", Hostname: host}, nil
}

// nameOfTunnel tells a name under the domain of the tunnel's own address, which the server gives the tunnel, from one on a domain
// of the workspace, which is bound to it.
func nameOfTunnel(stableEndpoint string, match api.TunnelRouteHostMatch) (api.TunnelRouteHostMatch, error) {
	host, web := strings.CutPrefix(stableEndpoint, "https://")
	_, base, _ := strings.Cut(host, ".")
	label, domain, _ := strings.Cut(match.Hostname, ".")
	if !web || base == "" || domain != base {
		return match, nil
	}
	if label == "*" {
		return match, errors.New("wildcards work on your own domains only")
	}
	return api.TunnelRouteHostMatch{Type: "managed_exact", Hostname: match.Hostname}, nil
}

func resolveTunnelRoute(ctx context.Context, client *api.Client, tunnel, value string) (api.TunnelRoute, error) {
	if ctx == nil || client == nil || strings.TrimSpace(tunnel) == "" || strings.TrimSpace(value) == "" || tunnel != strings.TrimSpace(tunnel) || value != strings.TrimSpace(value) {
		return api.TunnelRoute{}, api.ErrUnsafeTunnelResponse
	}
	cursor := ""
	seen := map[string]struct{}{cursor: {}}
	matches := make(map[string]api.TunnelRoute)
	for pageNumber := 0; pageNumber < 10; pageNumber++ {
		page, err := retryTunnelRead(ctx, func() (api.TunnelRoutePage, error) {
			return client.ListTunnelRoutesV1(ctx, tunnel, cursor, 200)
		})
		if err != nil {
			return api.TunnelRoute{}, err
		}
		for _, route := range page.Items {
			if route.ID == value || route.Name == value {
				matches[route.ID] = route
				if len(matches) > 1 {
					return api.TunnelRoute{}, &TunnelRouteSelectorAmbiguousError{}
				}
			}
		}
		if page.NextCursor == "" {
			if len(matches) == 1 {
				for _, route := range matches {
					return route, nil
				}
			}
			return api.TunnelRoute{}, errors.New("tunnel route was not found")
		}
		if _, exists := seen[page.NextCursor]; exists {
			return api.TunnelRoute{}, api.ErrUnsafeTunnelResponse
		}
		seen[page.NextCursor] = struct{}{}
		cursor = page.NextCursor
	}
	return api.TunnelRoute{}, api.ErrUnsafeTunnelResponse
}

// onlyTunnelRoute is the tunnel's route when it has exactly one, so --route can be left out; with several it asks for --route.
func onlyTunnelRoute(ctx context.Context, client *api.Client, tunnel string) (api.TunnelRoute, error) {
	page, err := retryTunnelRead(ctx, func() (api.TunnelRoutePage, error) {
		return client.ListTunnelRoutesV1(ctx, tunnel, "", 2)
	})
	if err != nil {
		return api.TunnelRoute{}, err
	}
	switch {
	case len(page.Items) == 1 && page.NextCursor == "":
		return page.Items[0], nil
	case len(page.Items) == 0:
		return api.TunnelRoute{}, localArgumentError("the tunnel has no route to serve; add one with pb tunnel route add")
	default:
		return api.TunnelRoute{}, localArgumentError("the tunnel has several routes; choose one with --route")
	}
}
