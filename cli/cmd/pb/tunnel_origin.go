package main

import (
	"errors"
	"fmt"
	"net"
	"path"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/cliout"
	"github.com/spf13/cobra"

	sharedprotocol "github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

func splitTunnelOrigin(value string) (string, string, error) {
	value = strings.TrimSpace(value)
	at := strings.Index(value, "://")
	if at < 1 || at == len(value)-3 {
		return "", "", originUsage("the origin needs a scheme and an address, such as http://127.0.0.1:8080 or, for a TCP route, tcp://127.0.0.1:5432")
	}
	scheme := value[:at]
	if scheme != "http" && scheme != "https" && scheme != "h2c" && scheme != "unix" && scheme != "tcp" && scheme != "udp" {
		return "", "", originUsage("origin scheme must be http, https, h2c, unix, tcp, or udp")
	}
	address := value[at+3:]
	if address != strings.TrimSpace(address) || len(address) > 512 || strings.ContainsAny(address, "\x00\r\n\t@?#") {
		return "", "", originUsage("origin address is invalid")
	}
	if scheme == "unix" {
		if !strings.HasPrefix(address, "/") || path.Clean(address) != address {
			return "", "", originUsage("Unix origin must be a clean absolute path")
		}
	} else {
		host, portText, splitErr := net.SplitHostPort(address)
		port, portErr := strconv.Atoi(portText)
		if splitErr != nil || !validTunnelCLIOriginHost(host) || portErr != nil || port < 1 || port > 65535 || strconv.Itoa(port) != portText {
			return "", "", originUsage("origin must contain a canonical host and port")
		}
	}
	return scheme, address, nil
}

// originUsage says what is wrong with an origin: a plain error is shown only as "could not finish the command".
// The value itself is never repeated: it may hold credentials.
func originUsage(message string) error {
	return usageError{err: errors.New(message), publicMessage: message}
}

func validTunnelCLIName(value string, maximum int) bool {
	if len(value) < 1 || len(value) > maximum || value[0] == '.' || value[0] == '_' || value[0] == '-' {
		return false
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func validTunnelCLIHostname(value string) bool {
	if len(value) < 1 || len(value) > 253 || value != strings.TrimSpace(value) || strings.ContainsAny(value, "\x00\r\n\t /?#@:") {
		return false
	}
	value = strings.TrimPrefix(value, "*.")
	parts := strings.Split(value, ".")
	if len(parts) < 2 {
		return false
	}
	for _, part := range parts {
		if len(part) < 1 || len(part) > 63 || part[0] == '-' || part[len(part)-1] == '-' {
			return false
		}
		for _, r := range part {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
				return false
			}
		}
	}
	return true
}

func validTunnelCLIOriginHost(value string) bool {
	if net.ParseIP(value) != nil || strings.EqualFold(value, "localhost") {
		return true
	}
	if len(value) < 1 || len(value) > 253 || value != strings.TrimSpace(value) || strings.ContainsAny(value, "\x00\r\n\t /?#@:") {
		return false
	}
	for _, part := range strings.Split(value, ".") {
		if len(part) < 1 || len(part) > 63 || part[0] == '-' || part[len(part)-1] == '-' {
			return false
		}
		for _, r := range part {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
				return false
			}
		}
	}
	return true
}

func tunnelRouteOriginFlags(command *cobra.Command, preserveDefault bool) {
	command.Flags().Bool("preserve-host", preserveDefault, "preserve the incoming Host header")
	command.Flags().String("host-header", "", "override the origin Host header")
	command.Flags().Bool("clear-host-header", false, "remove the origin Host override")
	command.Flags().String("tls-verification", "", "origin TLS verification: system, custom_ca, pinned (shows the origin certificate and pins it), or insecure")
	command.Flags().String("tls-pin", "", "pin the origin certificate by its fingerprint (sha256:<hex>), without connecting")
	command.Flags().String("tls-server-name", "", "explicit origin TLS server name")
	command.Flags().Bool("clear-tls-server-name", false, "remove the explicit origin TLS server name")
	command.Flags().String("tls-ca", "", "trust this CA for the origin (PEM file, e.g. Caddy's tls internal root); sets custom_ca")
	command.Flags().String("client-credential-reference", "", "protected origin mTLS credential reference")
	command.Flags().Bool("clear-client-credential-reference", false, "remove the origin mTLS credential reference")
}

func tunnelRouteOriginFlagsChanged(command *cobra.Command) bool {
	for _, name := range []string{"preserve-host", "host-header", "clear-host-header", "tls-verification", "tls-pin", "tls-server-name", "clear-tls-server-name", "tls-ca", "client-credential-reference", "clear-client-credential-reference"} {
		if command.Flags().Changed(name) {
			return true
		}
	}
	return false
}

func applyTunnelRouteOriginFlags(command *cobra.Command, origin api.TunnelRouteOrigin) (api.TunnelRouteOrigin, error) {
	if command.Flags().Changed("preserve-host") {
		origin.PreserveHost, _ = command.Flags().GetBool("preserve-host")
	}
	hostHeader, _ := command.Flags().GetString("host-header")
	clearHostHeader, _ := command.Flags().GetBool("clear-host-header")
	if command.Flags().Changed("host-header") && clearHostHeader {
		return api.TunnelRouteOrigin{}, errors.New("--host-header and --clear-host-header cannot be combined")
	}
	if command.Flags().Changed("host-header") {
		if !validTunnelCLIOriginHost(hostHeader) {
			return api.TunnelRouteOrigin{}, errors.New("host-header is invalid")
		}
		origin.HostOverride = &hostHeader
	} else if clearHostHeader {
		origin.HostOverride = nil
	}
	if origin.Scheme != "https" {
		for _, name := range []string{"tls-verification", "tls-pin", "tls-server-name", "clear-tls-server-name", "tls-ca", "client-credential-reference", "clear-client-credential-reference"} {
			if command.Flags().Changed(name) {
				return api.TunnelRouteOrigin{}, errors.New("origin TLS flags require an https:// origin")
			}
		}
		origin.TLS = nil
		return origin, nil
	}
	if origin.TLS == nil {
		origin.TLS = &api.TunnelRouteTLS{Verification: "system"}
	}
	tls := *origin.TLS
	if command.Flags().Changed("tls-verification") {
		tls.Verification, _ = command.Flags().GetString("tls-verification")
		switch tls.Verification {
		case "system", "custom_ca", "pinned", "insecure":
		default:
			return api.TunnelRouteOrigin{}, errors.New("tls-verification must be system, custom_ca, pinned, or insecure")
		}
	}
	if pin, _ := command.Flags().GetString("tls-pin"); command.Flags().Changed("tls-pin") {
		pin = strings.ToLower(strings.ReplaceAll(pin, ":", "")) // also accept openssl's AB:CD:… form
		pin = "sha256:" + strings.TrimPrefix(pin, "sha256")
		if !tunnelTLSPinPattern.MatchString(pin) {
			return api.TunnelRouteOrigin{}, errors.New("tls-pin must be sha256: followed by 64 hex digits")
		}
		if command.Flags().Changed("tls-verification") && tls.Verification != "pinned" {
			return api.TunnelRouteOrigin{}, errors.New("--tls-pin needs --tls-verification pinned (or no --tls-verification)")
		}
		tls.Verification, tls.Pin = "pinned", &pin
	}
	serverName, _ := command.Flags().GetString("tls-server-name")
	clearServerName, _ := command.Flags().GetBool("clear-tls-server-name")
	if command.Flags().Changed("tls-server-name") && clearServerName {
		return api.TunnelRouteOrigin{}, errors.New("--tls-server-name and --clear-tls-server-name cannot be combined")
	}
	if command.Flags().Changed("tls-server-name") {
		if !validTunnelCLIOriginHost(serverName) {
			return api.TunnelRouteOrigin{}, errors.New("tls-server-name is invalid")
		}
		tls.ServerName = &serverName
	} else if clearServerName {
		tls.ServerName = nil
	}
	if path, _ := command.Flags().GetString("tls-ca"); command.Flags().Changed("tls-ca") {
		ca, err := readOriginCA(path)
		if err != nil {
			return api.TunnelRouteOrigin{}, err
		}
		if command.Flags().Changed("tls-verification") && tls.Verification != "custom_ca" {
			return api.TunnelRouteOrigin{}, errors.New("--tls-ca needs --tls-verification custom_ca (or no --tls-verification)")
		}
		tls.CA, tls.Verification = &ca, "custom_ca"
	}
	clientReference, _ := command.Flags().GetString("client-credential-reference")
	clearClient, _ := command.Flags().GetBool("clear-client-credential-reference")
	if command.Flags().Changed("client-credential-reference") && clearClient {
		return api.TunnelRouteOrigin{}, errors.New("--client-credential-reference and --clear-client-credential-reference cannot be combined")
	}
	if command.Flags().Changed("client-credential-reference") {
		if strings.TrimSpace(clientReference) == "" {
			return api.TunnelRouteOrigin{}, errors.New("client-credential-reference is invalid")
		}
		tls.ClientCredentialReference = &clientReference
	} else if clearClient {
		tls.ClientCredentialReference = nil
	}
	if tls.Verification != "custom_ca" {
		tls.CA = nil
	} else if tls.CA == nil {
		return api.TunnelRouteOrigin{}, errors.New("custom_ca TLS verification needs --tls-ca <file> (the CA's PEM certificate)")
	}
	if tls.Verification != "pinned" {
		tls.Pin = nil
	} else if tls.Pin == nil || command.Flags().Changed("tls-verification") && !command.Flags().Changed("tls-pin") {
		// A new pin, or a re-pin after the origin's certificate changed: show what it presents now.
		pin, err := fetchOriginPin(command, origin.Address, tls.ServerName)
		if err != nil {
			return api.TunnelRouteOrigin{}, err
		}
		tls.Pin = &pin
	}
	if tls.Verification == "insecure" && command.Flags().Changed("tls-verification") && !sharedprotocol.OriginHostIsLoopback(origin.Address) {
		cliout.Warning(command.ErrOrStderr(), fmt.Sprintf("%s is not on this machine; with verification off, anyone on the path can intercept it unnoticed. --tls-verification pinned checks its certificate instead.", origin.Address))
	}
	origin.TLS = &tls
	return origin, nil
}

func normalizeTunnelCLIPathPrefix(value string) (string, error) {
	value = strings.TrimSuffix(value, "*")
	if value == "" || !strings.HasPrefix(value, "/") || len(value) > 2048 || strings.ContainsAny(value, "\x00\r\n\x7f*") {
		return "", errors.New("path must be an absolute URL prefix")
	}
	return value, nil
}
