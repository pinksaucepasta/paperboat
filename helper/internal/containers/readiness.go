package containers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/capver"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/runtimeargs"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

type NodeReadiness struct {
	NodeID       string     `json:"node_id"`
	Capability   string     `json:"capability"`
	Ready        bool       `json:"ready"`
	ProcessEpoch string     `json:"process_epoch"`
	ServerTime   time.Time  `json:"server_time"`
	ValidUntil   *time.Time `json:"valid_until"`
	// PublicIngressVerifiedAt is when the control plane last reached this node at its endpoint host.
	PublicIngressVerifiedAt *time.Time `json:"public_ingress_verified_at"`
}

// ResponseError is a server refusal by status. SupportReference is the one the server answered under: the one the
// request sent, which the server adopts, else the one it minted (invariant: shown = GlitchTip = stored).
// The text omits the reference: whoever shows the failure shows the reference (RequestReference) once.
type ResponseError struct {
	Step             string // what pbh was doing, e.g. "check node readiness"
	Status           int
	SupportReference string
	Message          string // the server's own explanation, when it gave one
}

func (e ResponseError) Error() string {
	text := e.Step + ": server returned HTTP " + strconv.Itoa(e.Status)
	if e.Message != "" {
		text += ": " + e.Message
	}
	return text
}

// Is makes the update-floor refusal (HTTP 426) match ErrUpdateRequired.
func (e ResponseError) Is(target error) bool {
	return target == ErrUpdateRequired && e.Status == http.StatusUpgradeRequired
}

// sendReference puts the request's support reference on req: the invocation's own (so what pbh shows, reports and the
// server stores are one), else a fresh one. It returns what was sent.
func sendReference(ctx context.Context, req *http.Request) string {
	reference := reporting.SupportReference(ctx)
	if reference == "" {
		reference = supportref.New()
	}
	req.Header.Set(supportref.Header, reference)
	return reference
}

// answeredReference is the reference the server answered under (its header), else the one sent.
func answeredReference(response *http.Response, sent string) string {
	if answered := response.Header.Get(supportref.Header); supportref.Valid(answered) {
		return answered
	}
	return sent
}

// RequestReference is the support reference a failed server request carries, or "".
func RequestReference(err error) string {
	var response ResponseError
	if errors.As(err, &response) {
		return response.SupportReference
	}
	return ""
}

type nodeClient struct {
	url, credential, nodeID, capability string
	http                                *http.Client
}

// NodeIDs are the ids of the edge and relay installed in dir; none when there is neither.
func NodeIDs(dir string) []string {
	var ids []string
	for _, capability := range []string{"tunnel", "relay"} {
		node, err := newNodeClient(capability, filepath.Join(dir, capability))
		if err == nil && node.nodeID != "" && !slices.Contains(ids, node.nodeID) {
			ids = append(ids, node.nodeID)
		}
	}
	return ids
}

func newNodeClient(capability, dir string) (*nodeClient, error) {
	args, _, err := runtimeargs.Expand([]string{"run", "--state-dir", dir})
	if err != nil {
		return nil, err
	}
	get := func(flag string) string {
		for i := 0; i+1 < len(args); i++ {
			if args[i] == flag {
				return args[i+1]
			}
		}
		return ""
	}
	node := &nodeClient{nodeID: get("-node-id"), capability: capability, url: get("-control-url")}
	caPath := get("-control-ca")
	if capability == "tunnel" {
		var d struct {
			ControlURL string `json:"control_url"`
			ControlCA  string `json:"control_ca_file"`
		}
		file, err := os.Open(filepath.Join(dir, "deployment.json"))
		if err != nil {
			return nil, err
		}
		err = json.NewDecoder(io.LimitReader(file, 1<<20)).Decode(&d)
		file.Close()
		if err != nil {
			return nil, errors.New("read runtime control configuration failed")
		}
		node.url, caPath = d.ControlURL, d.ControlCA
	}
	parsed, err := url.Parse(node.url)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || node.nodeID == "" {
		return nil, errors.New("runtime control address or node identity is invalid")
	}
	credentialPath := filepath.Join(dir, "runtime.credential")
	info, err := os.Lstat(credentialPath)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 4096 {
		return nil, errors.New("runtime credential must be a bounded owner-only regular file")
	}
	credential, err := os.ReadFile(credentialPath)
	if err != nil {
		return nil, err
	}
	defer clear(credential)
	if len(credential) > 4096 {
		return nil, errors.New("runtime credential is oversized")
	}
	node.credential = strings.TrimSpace(string(credential))
	if len(node.credential) < 32 {
		return nil, errors.New("runtime credential is missing")
	}
	// The server beside this node is asked on loopback: port 443 opens only once this node runs.
	node.http, err = serverClient(filepath.Dir(dir), strings.TrimRight(node.url, "/"), caPath, 5*time.Second)
	return node, err
}

// controlClient reaches the control plane, trusting the CA certificates in caPath too when it is set.
func controlClient(caPath string, timeout time.Duration) (*http.Client, error) {
	return controlClientDialing(caPath, timeout, nil)
}

// controlClientDialing is controlClient that connects with dial, when given, whatever the address says.
func controlClientDialing(caPath string, timeout time.Duration, dial func(context.Context, string, string) (net.Conn, error)) (*http.Client, error) {
	//paperboat:allow-source-policy default-http owner=helper-containers reason=owned-clone-bounded-timeout-no-redirect
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS13}
	if dial != nil {
		transport.DialContext, transport.Proxy = dial, nil
		transport.DisableKeepAlives = true // a kept connection stays on the server an upgrade retires, which waits for it to close
	}
	if caPath != "" {
		pem, err := os.ReadFile(caPath)
		if err != nil {
			return nil, err
		}
		pool, err := x509.SystemCertPool()
		if err != nil {
			return nil, err
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("runtime control CA is invalid")
		}
		transport.TLSClientConfig.RootCAs = pool
	}
	return &http.Client{Transport: capver.Transport(transport), Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, nil
}

func (n *nodeClient) readiness(ctx context.Context) (NodeReadiness, error) {
	var result NodeReadiness
	req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(n.url, "/")+"/v1/selfhost/runtime-readiness", nil)
	if err != nil {
		return result, err
	}
	req.Header.Set("Authorization", "Bearer "+n.credential)
	sent := sendReference(ctx, req)
	response, err := n.http.Do(req)
	if err != nil {
		return result, err
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return result, ResponseError{Step: "check node readiness", Status: response.StatusCode, SupportReference: answeredReference(response, sent)}
	}
	var wire struct {
		Data NodeReadiness `json:"data"`
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 16385))
	if err != nil || len(body) > 16384 {
		return result, errors.New("node readiness response exceeded its size limit")
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	if err := decoder.Decode(&wire); err != nil {
		return result, errors.New("node readiness response is invalid")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return result, errors.New("node readiness response is oversized or has trailing data")
	}
	result = wire.Data
	if result.NodeID != n.nodeID || result.Capability != n.capability || result.ServerTime.IsZero() || (result.Ready && (result.ProcessEpoch == "" || result.ValidUntil == nil || !result.ValidUntil.After(result.ServerTime))) {
		return NodeReadiness{}, errors.New("node readiness identity or freshness is invalid")
	}
	return result, nil
}

// PortProbe is the control plane's view of one test port on this node's public address.
type PortProbe struct {
	Reachable bool   `json:"reachable"`
	Detail    string `json:"detail"`
}

// ProbePort asks the control plane to reach this node's public address on port over transport ("tcp" or
// "udp"). A public-range TCP port expects nonce echoed back by a listener the caller has opened there; an
// edge or relay node port takes no nonce (""), since the service itself holds it. dir is the installation
// state directory; the tunnel component's runtime files live in its "tunnel" subdirectory.
func ProbePort(ctx context.Context, dir, transport string, port int, nonce string) (PortProbe, error) {
	node, err := newNodeClient("tunnel", filepath.Join(dir, "tunnel"))
	if err != nil {
		return PortProbe{}, err
	}
	request := map[string]any{"transport": transport, "port": port}
	if nonce != "" { // the server refuses an empty nonce; node ports take none
		request["nonce"] = nonce
	}
	body, err := json.Marshal(request)
	if err != nil {
		return PortProbe{}, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(node.url, "/")+"/v1/selfhost/port-probe", bytes.NewReader(body))
	if err != nil {
		return PortProbe{}, err
	}
	req.Header.Set("Authorization", "Bearer "+node.credential)
	req.Header.Set("Content-Type", "application/json")
	sent := sendReference(ctx, req)
	node.http.Timeout = 15 * time.Second
	response, err := node.http.Do(req)
	if err != nil {
		return PortProbe{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return PortProbe{}, ResponseError{Step: "probe the port", Status: response.StatusCode, SupportReference: answeredReference(response, sent)}
	}
	var wire struct {
		Data PortProbe `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&wire); err != nil || wire.Data.Detail == "" {
		return PortProbe{}, errors.New("port probe response is invalid")
	}
	return wire.Data, nil
}

// IngressState is the control plane's verdict on this node's endpoint host. Reason says what a probe from
// this host sees there when the control plane has not verified it: unresolved, unreachable,
// identity_mismatch, or pending (this host sees the node's own identity; the control plane has not looked yet).
type IngressState struct {
	Verified bool
	Reason   string
}

// CheckIngress reads the verdict with the node's own credential. dir is the installation state directory.
func CheckIngress(ctx context.Context, dir, host string) (IngressState, error) {
	node, err := newNodeClient("tunnel", filepath.Join(dir, "tunnel"))
	if err != nil {
		return IngressState{}, err
	}
	readiness, err := node.readiness(ctx)
	if err != nil {
		return IngressState{}, err
	}
	if readiness.PublicIngressVerifiedAt != nil {
		return IngressState{Verified: true}, nil
	}
	raw, err := os.ReadFile(filepath.Join(dir, "tls.crt"))
	if err != nil {
		return IngressState{}, fmt.Errorf("read the node identity: %w", err)
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return IngressState{}, errors.New("the node identity file holds no certificate")
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return IngressState{}, fmt.Errorf("parse the node identity: %w", err)
	}
	return IngressState{Reason: probeEndpoint(ctx, host, "443", sha256.Sum256(leaf.RawSubjectPublicKeyInfo), net.DefaultResolver.LookupHost)}, nil
}

// probeEndpoint dials every address of host and checks that the server there presents the node identity
// (the same pin the control plane uses).
func probeEndpoint(ctx context.Context, host, port string, pin [32]byte, lookup func(context.Context, string) ([]string, error)) string {
	addresses, err := lookup(ctx, host)
	if err != nil || len(addresses) == 0 {
		return "unresolved"
	}
	reason := "pending"
	for _, address := range addresses {
		dialer := &tls.Dialer{NetDialer: &net.Dialer{Timeout: 4 * time.Second}, Config: &tls.Config{MinVersion: tls.VersionTLS13, InsecureSkipVerify: true, ServerName: host}}
		conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(address, port))
		if err != nil {
			return "unreachable"
		}
		peers := conn.(*tls.Conn).ConnectionState().PeerCertificates
		conn.Close()
		if len(peers) == 0 || sha256.Sum256(peers[0].RawSubjectPublicKeyInfo) != pin {
			reason = "identity_mismatch"
		}
	}
	return reason
}
