// Package config parses the edge's two configuration inputs: the process flags (node and pool
// identity, loopback health address, state path, shutdown timeout) and the strict deployment document
// (control plane URL and credentials, listeners, certificates, base domains, limits). Both are
// validated before the service starts and reject unknown fields, relative paths and unsafe addresses.
package config

import (
	"flag"
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/edgeerrors"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
)

const maxShutdownTimeout = 5 * time.Minute

// DefaultShutdownTimeout bounds a stopping edge. Half of it is the drain: open visitor streams (WebSockets)
// keep running up to 60 s after a roll before they are cut. pbh waits for it (helper containers.DrainTimeout).
const DefaultShutdownTimeout = 2 * time.Minute

var defaultHealthAddress = fmt.Sprintf("127.0.0.1:%d", edgeports.EdgeHealth)

var identityPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,127}$`)

type Config struct {
	NodeID          string
	EdgePool        string
	RelayID         string
	RelayRegion     string
	RelayName       string
	HealthAddress   string
	StatePath       string
	DeploymentPath  string
	ShutdownTimeout time.Duration
}

func Parse(args []string) (Config, error) {
	fs := flag.NewFlagSet("paperboat-edge", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var cfg Config
	fs.StringVar(&cfg.NodeID, "node-id", "", "stable edge node identity")
	fs.StringVar(&cfg.EdgePool, "edge-pool", "default", "assigned edge pool")
	fs.StringVar(&cfg.RelayID, "relay-id", "", "stable public relay identity")
	fs.StringVar(&cfg.RelayRegion, "relay-region", "", "public relay region")
	fs.StringVar(&cfg.RelayName, "relay-name", "", "public relay display name")
	fs.StringVar(&cfg.HealthAddress, "health-address", defaultHealthAddress, "private health listener")
	fs.StringVar(&cfg.StatePath, "state-path", "state/edge-state.json", "private durable edge state path")
	fs.StringVar(&cfg.DeploymentPath, "deployment-config", "", "strict deployment JSON path")
	fs.DurationVar(&cfg.ShutdownTimeout, "shutdown-timeout", DefaultShutdownTimeout, "bounded shutdown duration")
	if err := fs.Parse(args); err != nil {
		return Config{}, invalid("arguments", err)
	}
	if fs.NArg() != 0 {
		return Config{}, invalid("arguments", fmt.Errorf("unexpected positional arguments"))
	}
	if !identityPattern.MatchString(cfg.NodeID) {
		return Config{}, invalid("node-id", fmt.Errorf("must match %s", identityPattern))
	}
	if !identityPattern.MatchString(cfg.EdgePool) {
		return Config{}, invalid("edge-pool", fmt.Errorf("must match %s", identityPattern))
	}
	if cfg.RelayID == "" {
		cfg.RelayID = cfg.NodeID
	}
	if cfg.RelayRegion == "" {
		cfg.RelayRegion = cfg.EdgePool
	}
	if cfg.RelayName == "" {
		cfg.RelayName = cfg.RelayRegion
	}
	if !identityPattern.MatchString(cfg.RelayID) {
		return Config{}, invalid("relay-id", fmt.Errorf("must match %s", identityPattern))
	}
	if !identityPattern.MatchString(cfg.RelayRegion) {
		return Config{}, invalid("relay-region", fmt.Errorf("must match %s", identityPattern))
	}
	if value := strings.TrimSpace(cfg.RelayName); value == "" || len(value) > 80 || strings.ContainsAny(value, "\r\n\x00") {
		return Config{}, invalid("relay-name", fmt.Errorf("must be a bounded single-line name"))
	} else {
		cfg.RelayName = value
	}
	if err := validatePrivateAddress(cfg.HealthAddress); err != nil {
		return Config{}, invalid("health-address", err)
	}
	if cfg.StatePath == "" || len(cfg.StatePath) > 4096 || strings.ContainsRune(cfg.StatePath, 0) {
		return Config{}, invalid("state-path", fmt.Errorf("must be a bounded non-empty path"))
	}
	if cfg.DeploymentPath != "" && (len(cfg.DeploymentPath) > 4096 || strings.ContainsRune(cfg.DeploymentPath, 0)) {
		return Config{}, invalid("deployment-config", fmt.Errorf("must be a bounded path"))
	}
	if cfg.ShutdownTimeout <= 0 || cfg.ShutdownTimeout > maxShutdownTimeout {
		return Config{}, invalid("shutdown-timeout", fmt.Errorf("must be greater than zero and at most %s", maxShutdownTimeout))
	}
	return cfg, nil
}

// NodeName is the name a visitor and support see for this node. A Paperboat global node is installed with its server
// name, <region>-<label>.<domain> (server/internal/selfhost NodeName), as connector_advertise_host, so the name is that
// host's first label, for example europe-helsinki-1. A self-hosted node has no such name (its host is the operator's
// own), so it is the name the operator gave the installation (-relay-name). -node-id is an internal id, never shown.
func NodeName(cfg Config, d Deployment) string {
	if d.SelfHosted {
		// The operator's name is free text (spaces, any Unicode): the visible name is its printable ASCII, so it is
		// safe as a header value on HTTP/1.1, 2 and 3.
		return strings.TrimSpace(strings.Map(func(r rune) rune {
			if r >= 0x20 && r < 0x7f {
				return r
			}
			return -1
		}, cfg.RelayName))
	}
	if net.ParseIP(d.ConnectorAdvertiseHost) != nil { // an address has no name; the first octet is not one
		return ""
	}
	label, _, _ := strings.Cut(d.ConnectorAdvertiseHost, ".")
	return label
}

func validatePrivateAddress(address string) error {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("invalid listener address: %w", err)
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("listener must use an explicit loopback IP")
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 1 || portNumber > 65535 {
		return fmt.Errorf("listener must use a fixed nonzero port")
	}
	return nil
}

func invalid(field string, cause error) error {
	return edgeerrors.Wrap(edgeerrors.CodeConfigInvalid, "invalid "+field, "correct the static configuration and restart", cause)
}
