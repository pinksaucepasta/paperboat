package main

import (
	"errors"
	"net"
	"strconv"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/tunnelrouterules"
	"github.com/spf13/cobra"
)

// confirmAbusedUDP asks once before a UDP service that is often abused to flood other people gets a public address. The
// server refuses such a target without the acknowledgement this returns.
func confirmAbusedUDP(command *cobra.Command, scheme, address string) (acknowledged bool, err error) {
	if scheme != "udp" {
		return false, nil
	}
	warning := tunnelrouterules.AbusedService(address)
	if warning == "" {
		return false, nil
	}
	if err := confirmOr(command, warning+" Share it?", warning+" To share it, run the command again with --yes."); err != nil {
		return false, err
	}
	return true, nil
}

func udpEndpoint(route api.TunnelRoute) string {
	return net.JoinHostPort(route.HostMatch.Hostname, strconv.Itoa(int(route.PublicUDPPort)))
}

func addRegionFlag(command *cobra.Command) {
	command.Flags().String("region", "", "your own edges only: the region (id or exact name) a public TCP or UDP tunnel comes in on (default: the workspace's primary region)")
}

func regionFlag(command *cobra.Command, protocol string) (string, error) {
	region, _ := command.Flags().GetString("region")
	if region != "" && protocol != "tcp" && protocol != "udp" {
		return "", localArgumentError("--region is for public TCP and UDP tunnels")
	}
	return region, nil
}

func addProxyProtocolFlag(command *cobra.Command) {
	command.Flags().String("proxy-protocol", "off", "udp: put the client's address (PROXY v2) before no packet, a client's first packet, or every packet (off, first, every)")
}

func proxyProtocolFlag(command *cobra.Command, protocol string) (string, error) {
	mode, _ := command.Flags().GetString("proxy-protocol")
	if mode != "off" && mode != "first" && mode != "every" {
		return "", errors.New("proxy-protocol must be off, first or every")
	}
	if protocol != "udp" {
		if mode != "off" {
			return "", errors.New("--proxy-protocol applies to udp routes only")
		}
		return "", nil
	}
	return mode, nil
}
