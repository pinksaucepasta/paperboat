package main

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/machineservices"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

// sharedTargetFlag reports whether a flag says what the tunnel shares.
func sharedTargetFlag(command *cobra.Command) bool {
	for _, name := range []string{"from", "port", "tcp", "udp", "service"} {
		if command.Flags().Changed(name) {
			return true
		}
	}
	return false
}

// tunnelService finds the service --service names ([scheme://]name[:port]), the origin its port would be on this machine, and
// the address of the device it is on ("" for this machine).
func tunnelService(ctx context.Context, client *api.Client, ref string) (input *api.TunnelServiceInput, origin, device string, err error) {
	scheme, name, port, err := parseTunnelService(ref)
	if err != nil {
		return nil, "", "", err
	}
	service, err := resolveService(ctx, client, name)
	if err != nil {
		return nil, "", "", err
	}
	if port, err = tunnelServicePort(service, port); err != nil {
		return nil, "", "", err
	}
	if scheme == "" {
		scheme = "http"
		if machineservices.WebPortTLS(port) {
			scheme = "https"
		}
	}
	if service.Kind != machineservices.KindPort {
		device = net.JoinHostPort(service.Target, strconv.Itoa(port))
	}
	return &api.TunnelServiceInput{ID: service.ID, Port: port}, fmt.Sprintf("%s://localhost:%d", scheme, port), device, nil
}

// routeTarget reads what a route leads to: --to, or --service as pb tunnel create takes it. device is as in tunnelService.
func routeTarget(command *cobra.Command) (origin api.TunnelRouteOrigin, device string, err error) {
	to, _ := command.Flags().GetString("to")
	ref, _ := command.Flags().GetString("service")
	if (to == "") == (ref == "") {
		return origin, "", localArgumentError("say where the route leads with one of --to, such as http://localhost:3000, or --service, such as nas:443")
	}
	var service *api.TunnelServiceInput
	if ref != "" {
		client, ctx, err := tunnelClient(command)
		if err != nil {
			return origin, "", err
		}
		if service, to, device, err = tunnelService(ctx, client, ref); err != nil {
			return origin, "", err
		}
	}
	if origin.Scheme, origin.Address, err = splitTunnelOrigin(to); err != nil {
		return origin, "", err
	}
	if service != nil {
		origin.Service = &tunnelv1.RouteService{ID: service.ID, Port: service.Port}
	}
	return origin, device, nil
}

// routeOriginAddress is where an origin is from this machine: a route of a service says only its name.
func routeOriginAddress(ctx context.Context, client *api.Client, origin api.TunnelRouteOrigin) (string, error) {
	if origin.Service == nil {
		return origin.Address, nil
	}
	service, err := resolveService(ctx, client, origin.Service.ID)
	if err != nil {
		return "", err
	}
	host := "localhost"
	if service.Kind != machineservices.KindPort {
		host = service.Target
	}
	return net.JoinHostPort(host, strconv.Itoa(origin.Service.Port)), nil
}

// routeOriginFlags is applyTunnelRouteOriginFlags for an origin that may be a service: its certificate is read at address.
// Like pb tunnel create it asks to trust the certificate of a device newly named, when nobody vouches for it.
func routeOriginFlags(command *cobra.Command, origin api.TunnelRouteOrigin, address, device string) (api.TunnelRouteOrigin, error) {
	shown := origin.Address
	origin.Address = address
	origin, err := applyTunnelRouteOriginFlags(command, origin)
	if err != nil {
		return origin, err
	}
	origin.Address = shown
	if device == "" || origin.Scheme != "https" || origin.TLS.Verification != "system" || command.Flags().Changed("tls-verification") {
		return origin, nil
	}
	pin, err := devicePin(command, device)
	if err == nil && pin != "" {
		origin.TLS.Verification, origin.TLS.Pin = "pinned", &pin
	}
	return origin, err
}

func parseTunnelService(ref string) (scheme, name string, port int, err error) {
	name = ref
	if before, after, ok := strings.Cut(ref, "://"); ok {
		scheme, name = strings.ToLower(before), after
		switch scheme {
		case "http", "https", "h2c", "tcp", "udp":
		default:
			return "", "", 0, localArgumentError("--service takes http, https, h2c, tcp or udp before the name, such as tcp://nas:22")
		}
	}
	if before, after, ok := strings.Cut(name, ":"); ok {
		name = before
		if port, err = strconv.Atoi(after); err != nil || port < 1 || port > 65535 {
			return "", "", 0, localArgumentError("port must be between 1 and 65535")
		}
	}
	if name == "" {
		return "", "", 0, localArgumentError("--service takes the name of an app or device, such as nas or nas:8443 (pb service ls)")
	}
	return scheme, name, port, nil
}

// tunnelServicePort is the port a tunnel of service opens: an app's own, or the one asked for of a device.
func tunnelServicePort(service api.Service, asked int) (int, error) {
	switch {
	case service.Kind == machineservices.KindSubnet:
		return 0, localArgumentError("a tunnel leads to one app or device, not to a network. Publish the device first: `pb service publish`")
	case service.MachineID == "":
		return 0, localArgumentError("this app is on every machine. Share its port on one: `pb tunnel create " + strconv.Itoa(service.Port) + "` there")
	case service.Port != 0 && asked != 0 && asked != service.Port:
		return 0, localArgumentError(fmt.Sprintf("%s is port %d", service.Name, service.Port))
	case service.Port != 0:
		return service.Port, nil
	case asked != 0:
		return asked, nil
	}
	if port, err := strconv.Atoi(string(service.Ports)); err == nil { // it has only one
		return port, nil
	}
	return 0, localArgumentError(fmt.Sprintf("say which port of the device, such as --service %s:443", service.Name))
}
