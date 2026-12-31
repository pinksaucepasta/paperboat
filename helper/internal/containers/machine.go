package containers

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// MainCodePrefix marks the code of a line that adds a machine to the installation (Servers in the admin panel); the token of a
// person's own node starts otherwise.
const MainCodePrefix = "pbm_"

const machineFile = "machine.json"

// Machine is this machine as its installation's server knows it: every request to the server is signed with Key.
type Machine struct {
	ID        string              `json:"id"`
	Key       ed25519.PrivateKey  `json:"key"`
	ServerURL string              `json:"server_url"`
	ControlCA string              `json:"control_ca,omitempty"` // the server's own CA, when its certificates come from one
	Parts     []installation.Part `json:"parts"`                // what the server knows it runs
	Node      *NodeSetup          `json:"node,omitempty"`       // nil without a node
	Address   string              `json:"address,omitempty"`    // where the server knows it
	Taking    []installation.Part `json:"taking,omitempty"`     // pages whose names still have to come here (ClaimPages)
	Loopback  string              `json:"loopback,omitempty"`   // the server's address on this machine when pbh did not install it (make dev)
}

// NodeSetup is what the server says about the node of this machine.
type NodeSetup struct {
	Region        string `json:"region"`
	EndpointHost  string `json:"endpoint_host"`
	TunnelDomain  string `json:"tunnel_domain"`
	RuntimeDomain string `json:"runtime_domain"`
}

// LoadMachine reads the identity in dir; os.ErrNotExist before this machine joined.
func LoadMachine(dir string) (Machine, error) {
	var m Machine
	data, err := readPrivateFile(filepath.Join(dir, machineFile), 16<<10)
	if err != nil {
		return m, err
	}
	if json.Unmarshal(data, &m) != nil || len(m.Key) != ed25519.PrivateKeySize || m.ID != installation.IDOf(m.Key.Public().(ed25519.PublicKey)) {
		return m, errors.New("the identity of this machine is damaged")
	}
	return m, nil
}

func (m Machine) save(dir string) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return WritePrivateFile(filepath.Join(dir, machineFile), data)
}

// Client reaches the installation's server. On the server's own machine it asks the server on loopback, so it works before the proxy
// has a certificate (which the server makes), before DNS does and while port 443 waits for the edge.
func (m Machine) Client(dir string, timeout time.Duration) (*http.Client, error) {
	if m.Loopback != "" {
		return loopbackClient(timeout, func() string { return m.Loopback })
	}
	return serverClient(dir, m.ServerURL, m.ControlCA, timeout)
}

func serverClient(dir, server, ca string, timeout time.Duration) (*http.Client, error) {
	c, err := LoadServerConfig(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err != nil || server != "https://"+c.APIHost() {
		return controlClient(ca, timeout)
	}
	return loopbackClient(timeout, func() string { return serverSlots[ServingSlot(dir)] }) // an upgrade changes it
}

func loopbackClient(timeout time.Duration, address func() string) (*http.Client, error) {
	client, err := controlClientDialing("", timeout, func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", address())
	})
	if err != nil {
		return nil, err
	}
	client.Transport = onLoopback{client.Transport}
	return client, nil
}

// onLoopback sends the requests without TLS, which ends at the proxy; the name asked for stays.
type onLoopback struct{ next http.RoundTripper }

func (l onLoopback) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme = "http"
	return l.next.RoundTrip(r)
}

func (l onLoopback) CloseIdleConnections() {
	if next, ok := l.next.(interface{ CloseIdleConnections() }); ok {
		next.CloseIdleConnections()
	}
}

// CodeParts asks what the code of an install line adds, before anything is installed.
func CodeParts(ctx context.Context, server, ca, code string) ([]installation.Part, error) {
	server, err := ServerAddress(server)
	if err != nil {
		return nil, err
	}
	client, err := controlClient(ca, 30*time.Second)
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(map[string]string{"code": code})
	if err != nil {
		return nil, err
	}
	var out struct {
		Data struct {
			Parts []installation.Part `json:"parts"`
		} `json:"data"`
	}
	err = postJoin(ctx, client, server+"/v1/selfhost/installation/join", payload, &out, nil)
	return out.Data.Parts, err
}

// JoinInstallation adds this machine with code and keeps who it is. A machine that is in already keeps its key and gets the code's
// parts beside those it has. regionName, regionID and nodeID (when non-empty) name the node's first region and full node ID.
func JoinInstallation(ctx context.Context, dir string, m Machine, code, name, address, version, regionName, regionID, nodeID string) (Machine, error) {
	server, err := ServerAddress(m.ServerURL)
	if err != nil {
		return m, err
	}
	m.ServerURL = server
	if known, err := LoadMachine(dir); err == nil {
		m.ID, m.Key = known.ID, known.Key
	} else if !errors.Is(err, os.ErrNotExist) {
		return m, err
	} else {
		public, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return m, err
		}
		m.ID, m.Key = installation.IDOf(public), key
		if err := m.save(dir); err != nil { // before it is sent: an answer that gets lost is asked for again with the same key
			return m, err
		}
	}
	var out struct {
		Data struct {
			Parts []installation.Part `json:"parts"`
			Node  *NodeSetup          `json:"node"`
			Key   string              `json:"client_address_key"`
		} `json:"data"`
	}
	in := map[string]string{"code": code, "public_key": base64.RawURLEncoding.EncodeToString(m.Key.Public().(ed25519.PublicKey)),
		"name": name, "address": address, "version": version}
	if regionName != "" {
		in["region_name"] = regionName
	}
	if regionID != "" {
		in["region_id"] = regionID
	}
	if nodeID != "" {
		in["node_id"] = nodeID
	}
	if err := m.post(ctx, dir, "/v1/selfhost/installation/join", in, &out); err != nil {
		return m, err
	}
	if out.Data.Key != "" {
		if len(out.Data.Key) > 512 || strings.ContainsFunc(out.Data.Key, unicode.IsControl) {
			return m, errors.New("the server's answer to this machine is invalid")
		}
		if err := WriteConsoleKey(dir, out.Data.Key); err != nil {
			return m, err
		}
	}
	for _, part := range out.Data.Parts {
		if (IsPage(part) || CanLeave(part) && !slices.Contains(out.Data.Parts, installation.Server)) && !slices.Contains(m.Parts, part) {
			m.Taking = append(m.Taking, part)
		}
	}
	m.Parts, m.Node, m.Address = out.Data.Parts, out.Data.Node, address
	return m, m.save(dir)
}

// ClaimNode has the server claim the node of this machine at the address it joined with; code is its claim code.
func (m Machine) ClaimNode(ctx context.Context, dir, code string) error {
	return m.post(ctx, dir, "/v1/selfhost/installation/node", map[string]string{"code": code}, &struct{}{})
}

func (m Machine) post(ctx context.Context, dir, path string, in, out any) error {
	client, err := m.Client(dir, time.Minute) // the server connects back to this machine before it answers (selfhost.Service.Enroll, 45 s)
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	payload, err := json.Marshal(in)
	if err != nil {
		return err
	}
	return postJoin(ctx, client, strings.TrimRight(m.ServerURL, "/")+path, payload, out, func(r *http.Request) {
		installation.Sign(r, m.ID, m.Key, payload)
	})
}

// Missing are the parts of want the server does not know this machine runs.
func (m Machine) Missing(want []installation.Part) []installation.Part {
	return slices.DeleteFunc(slices.Clone(want), func(part installation.Part) bool { return slices.Contains(m.Parts, part) })
}

// LocalCode asks the server that runs on this machine for a code that adds the machine itself.
func LocalCode(ctx context.Context, dir string, parts []installation.Part) (string, error) {
	names := make([]string, len(parts))
	for i, part := range parts {
		names[i] = string(part)
	}
	out, err := docker(ctx, "exec", ServerContainer(dir, "server"), "/usr/local/bin/paperboat-server", "admin", "machine-code", "-parts", strings.Join(names, ","))
	code := strings.TrimSpace(string(out))
	if err != nil || !strings.HasPrefix(code, MainCodePrefix) {
		return "", errors.New("the server gave no code to add its own machine (pbh logs server)")
	}
	return code, nil
}

// MachineCommand has the server on this machine print the install command for another machine that runs parts to out, or its reason
// against it to refusal.
func MachineCommand(ctx context.Context, dir, parts string, out, refusal io.Writer) error {
	return serverAdmin(ctx, dir, out, refusal, "machine-code", "-command", "-parts", parts)
}

// AdminLink has the server on this machine print a one-time link into the admin panel to out, or its reason against it to refusal.
func AdminLink(ctx context.Context, dir, email string, resetSecondFactor bool, out, refusal io.Writer) error {
	args := []string{"link"}
	if email != "" {
		args = append(args, "-email", email)
	}
	if resetSecondFactor {
		args = append(args, "-reset-second-factor")
	}
	return serverAdmin(ctx, dir, out, refusal, args...)
}

func serverAdmin(ctx context.Context, dir string, out, refusal io.Writer, args ...string) error {
	bounded, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	cmd := exec.CommandContext(bounded, "docker", append([]string{"exec", ServerContainer(dir, "server"), "/usr/local/bin/paperboat-server", "admin"}, args...)...)
	cmd.Stdout, cmd.Stderr, cmd.WaitDelay = out, refusal, 2*time.Second
	return cmd.Run()
}

// Maintenance has the server program switch maintenance or tell about it, in a container of its own: it also has to work when the
// server or the database does not.
func Maintenance(ctx context.Context, dir string, command []string, out, refusal io.Writer) error {
	c, err := LoadServerConfig(dir)
	if err != nil {
		return err
	}
	bounded, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(bounded, "docker", serverArgs(dir, c, installationOwner(dir), false,
		serverRun{command: append([]string{"maintenance"}, command...), in: LiveServerInputs(dir)})...)
	var said, reason bytes.Buffer
	cmd.Stdout, cmd.Stderr, cmd.WaitDelay = &said, &reason, 2*time.Second
	err = cmd.Run()
	for _, part := range []struct {
		to   io.Writer
		text string
	}{{out, said.String()}, {refusal, reason.String()}} { // it names the command to type, which is pbh's here
		if _, writeErr := io.WriteString(part.to, strings.ReplaceAll(part.text, "paperboat-server maintenance", "pbh maintenance")); writeErr != nil {
			return errors.Join(err, writeErr)
		}
	}
	return err
}
