package containers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/shared/nodemetrics"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// UpdateRequest is an update an operator asked this node for (Update in the console or admin).
type UpdateRequest struct {
	ID            string `json:"id"`
	TargetVersion string `json:"target_version"`
	State         string `json:"state"`
	WayBackHours  int    `json:"way_back_hours"` // how long the server may take this update back
}

// ServerRun is what a workspace's own server is to run now, and whether pbh still has to do its part of a port check.
type ServerRun struct {
	Tunnels    bool `json:"tunnels"`
	Relay      bool `json:"relay"`
	CheckPorts bool `json:"check_ports"`
}

// NodeCheck answers a check-in: the update to run, if any, and what to run (nil on a machine Paperboat runs).
type NodeCheck struct {
	Update *UpdateRequest `json:"update"`
	Run    *ServerRun     `json:"run"`
	// UsageKey: the edge's usage key is due (Renew), or the server has stored the new one as ID.
	UsageKey *UsageKeyAnswer `json:"usage_key"`
}

// UsageKeyAnswer is the server's answer about the key the node's edge signs its usage reports with.
type UsageKeyAnswer struct {
	Renew     bool   `json:"renew"`
	ID        string `json:"id"`
	PublicKey string `json:"public_key"`
}

// PortReport is pbh's part of a port check: whether a test connection from outside reached the range of public ports ("open",
// "closed", empty when it could not be tried), and the host firewall that lacks pbh's rules.
type PortReport struct {
	TCPRange string `json:"tcp_range"`
	UDPRange string `json:"udp_range"`
	Firewall string `json:"firewall"`
}

// ErrUpdateRequired means this pbh is below its update floor (HTTP 426); the ResponseError's Message says why and how to update.
var ErrUpdateRequired = errors.New("this pbh release is below the minimum supported version")

// UpdateNode is how pbh talks to the server about its own update, with its node's runtime credential.
type UpdateNode struct {
	node *nodeClient
	dir  string // the installation's state directory
}

// OpenUpdateNode uses the installation's tunnel component, else its relay, to reach the server.
func OpenUpdateNode(dir string) (*UpdateNode, error) {
	var lastErr error
	for _, capability := range []string{"tunnel", "relay"} {
		if _, err := os.Stat(filepath.Join(dir, capability, "runtime.args")); err != nil {
			lastErr = err
			continue
		}
		node, err := newNodeClient(capability, filepath.Join(dir, capability))
		if err == nil {
			return &UpdateNode{node: node, dir: dir}, nil
		}
		lastErr = err
	}
	return nil, fmt.Errorf("no claimed component to check updates with: %w", lastErr)
}

// ControlURL is the server this node is registered with.
func (u *UpdateNode) ControlURL() string { return strings.TrimRight(u.node.url, "/") }

// ServerVersion is the release the node's server runs.
func (u *UpdateNode) ServerVersion(ctx context.Context) (string, error) {
	return serverVersion(ctx, u.node.http, u.ControlURL())
}

// ServerVersion is the release the installation's server runs.
func (m Machine) ServerVersion(ctx context.Context, dir string) (string, error) {
	client, err := m.Client(dir, time.Minute)
	if err != nil {
		return "", err
	}
	defer client.CloseIdleConnections()
	return serverVersion(ctx, client, m.ServerURL)
}

func serverVersion(ctx context.Context, client *http.Client, server string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server+"/v1/server-version", nil)
	if err != nil {
		return "", err
	}
	response, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", ResponseError{Step: "ask for the server's version", Status: response.StatusCode}
	}
	var out struct {
		Data struct {
			Version string `json:"version"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 16<<10)).Decode(&out); err != nil {
		return "", errors.New("the server's version answer is invalid")
	}
	return out.Data.Version, nil
}

// Check reports this pbh's version, and on a machine Paperboat runs its usage, and returns what the server wants of it. It is called once a minute for as long as
// pbh runs, so each call is its own request under its own support reference: the server stores few occurrences per
// reference, and one process-long reference would stop being stored after a few failures.
func (u *UpdateNode) Check(ctx context.Context, version string, usage *nodemetrics.HostUsage) (NodeCheck, error) {
	ctx = reporting.WithSupportReference(ctx, reporting.Reference())
	var out struct {
		Data NodeCheck `json:"data"`
	}
	usageKey, nextUsageKey, _ := selfhost.UsageKey(u.dir) // unreadable state renews nothing; the supervisor reports it
	status, body, reference, err := u.post(ctx, "/v1/selfhost/update/check", struct {
		Version string                 `json:"version"`
		Usage   *nodemetrics.HostUsage `json:"usage,omitempty"`

		UsageKeyID   string `json:"usage_key_id,omitempty"`
		NextUsageKey string `json:"next_usage_key,omitempty"`
	}{version, usage, usageKey, nextUsageKey})
	if err != nil {
		return NodeCheck{}, err
	}
	switch {
	case status == http.StatusUpgradeRequired:
		var refusal struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(body, &refusal)
		if refusal.Error.Message == "" { // a proxy's or empty answer: still say what to do
			refusal.Error.Message = ErrUpdateRequired.Error() + ": run pbh update"
		}
		return NodeCheck{}, ResponseError{Step: "check for an update", Status: status, SupportReference: reference, Message: refusal.Error.Message}
	case status != http.StatusOK:
		return NodeCheck{}, ResponseError{Step: "check for an update", Status: status, SupportReference: reference}
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return NodeCheck{}, errors.New("could not read the server's answer to the update check")
	}
	return out.Data, nil
}

// Report records one step of the running update, with the exact failure and its support reference, which is also
// the one the request is sent under.
func (u *UpdateNode) Report(ctx context.Context, id, state, detail, supportReference string) error {
	ctx = reporting.WithSupportReference(ctx, supportReference) // ignored when empty or invalid
	status, _, reference, err := u.post(ctx, "/v1/selfhost/update/report", map[string]string{"id": id, "state": state, "detail": detail, "support_reference": supportReference})
	if err != nil {
		return err
	}
	if status != http.StatusNoContent {
		return ResponseError{Step: "report the update", Status: status, SupportReference: reference}
	}
	return nil
}

// ReportPorts sends this host's part of a port check; the server looks at the other ports before it answers.
func (u *UpdateNode) ReportPorts(ctx context.Context, report PortReport) error {
	ctx = reporting.WithSupportReference(ctx, reporting.Reference())
	u.node.http.Timeout = 30 * time.Second
	status, _, reference, err := u.post(ctx, "/v1/selfhost/port-report", report)
	if err != nil {
		return err
	}
	if status != http.StatusNoContent {
		return ResponseError{Step: "report the ports", Status: status, SupportReference: reference}
	}
	return nil
}

// post returns the status, body and the support reference the server answered under.
func (u *UpdateNode) post(ctx context.Context, path string, in any) (int, []byte, string, error) {
	payload, err := json.Marshal(in)
	if err != nil {
		return 0, nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.ControlURL()+path, bytes.NewReader(payload))
	if err != nil {
		return 0, nil, "", err
	}
	req.Header.Set("Authorization", "Bearer "+u.node.credential)
	req.Header.Set("Content-Type", "application/json")
	sent := sendReference(ctx, req)
	response, err := u.node.http.Do(req)
	if err != nil {
		return 0, nil, "", err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 16<<10))
	return response.StatusCode, body, answeredReference(response, sent), err
}
