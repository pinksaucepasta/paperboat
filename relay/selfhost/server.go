package selfhost

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// Handler performs each state transition under the installation's process lock.
func Handler(dir string, onClaim func(), observe func(context.Context, string, error)) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/selfhost/inspect", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		lock, err := lockState(dir)
		if err != nil {
			if observe != nil {
				observe(r.Context(), "selfhost_claim", err)
			}
			http.Error(w, "installation busy; retry", http.StatusServiceUnavailable)
			return
		}
		defer lock.Close()
		s, err := load(dir)
		if err != nil {
			if observe != nil {
				observe(r.Context(), "selfhost_claim", err)
			}
			http.Error(w, "installation state unavailable", http.StatusServiceUnavailable)
			return
		}
		if !authorized(r, s) {
			http.Error(w, "code invalid", http.StatusUnauthorized)
			return
		}
		if s.Claim == nil && time.Now().Unix() >= s.ExpiresAt {
			http.Error(w, "code expired", http.StatusGone)
			return
		}
		// Read the body only after the bearer is verified (decode bounds it).
		var req InspectRequest
		if err := decode(w, r, &req, maxInspectBodyBytes); err != nil {
			return
		}
		nonce, err := encoding.DecodeString(req.Nonce)
		if err != nil || len(nonce) < 16 || len(nonce) > 64 {
			http.Error(w, "invalid inspection nonce", 400)
			return
		}

		key, err := privateKey(s)
		if err != nil {
			if observe != nil {
				observe(r.Context(), "selfhost_claim", err)
			}
			http.Error(w, "installation identity unavailable", http.StatusServiceUnavailable)
			return
		}
		out := Inspection{Version: 1, Nonce: req.Nonce, InstallationKey: encoding.EncodeToString(key.Public().(ed25519.PublicKey)), Name: s.Config.Name, EndpointHost: s.Config.EndpointHost, EndpointIPv6: endpointIPv6(), ExpiresAt: s.ExpiresAt, Components: append([]Component(nil), s.Config.Components...)}
		certPEM, err := os.ReadFile(filepath.Join(dir, "tls.crt"))
		if err != nil {
			if observe != nil {
				observe(r.Context(), "selfhost_claim", err)
			}
			http.Error(w, "installation certificate unavailable", http.StatusServiceUnavailable)
			return
		}
		out.InfrastructureTLSCertificate = string(certPEM)

		if s.UsagePrivateKey != "" {
			usage, e := encoding.DecodeString(s.UsagePrivateKey)
			if e != nil || len(usage) != ed25519.PrivateKeySize {
				http.Error(w, "usage identity unavailable", http.StatusServiceUnavailable)
				return
			}
			for i := range out.Components {
				if out.Components[i].Capability == "tunnel" {
					out.Components[i].UsagePublicKey = encoding.EncodeToString(ed25519.PrivateKey(usage).Public().(ed25519.PublicKey))
				}
			}
		}
		out.Signature = sign(key, out)
		respond(w, out)
	})
	mux.HandleFunc("/v1/selfhost/claim", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		lock, err := lockState(dir)
		if err != nil {
			if observe != nil {
				observe(r.Context(), "selfhost_claim", err)
			}
			http.Error(w, "installation busy; retry", http.StatusServiceUnavailable)
			return
		}
		defer lock.Close()
		s, err := load(dir)
		if err != nil {
			if observe != nil {
				observe(r.Context(), "selfhost_claim", err)
			}
			http.Error(w, "installation state unavailable", http.StatusServiceUnavailable)
			return
		}
		if !authorized(r, s) {
			http.Error(w, "code invalid", http.StatusUnauthorized)
			return
		}
		// Read the body only after the bearer is verified (decode bounds it).
		var req ClaimRequest
		if err := decode(w, r, &req, connectorprotocol.MaximumSnapshotBytes); err != nil {
			return
		}
		req.ControlURL = strings.TrimRight(req.ControlURL, "/")
		hash := claimHash(req)
		if s.Claim != nil && s.ClaimHash != hash {
			http.Error(w, "code has already been claimed", http.StatusConflict)
			return
		}
		if s.Claim == nil && time.Now().Unix() >= s.ExpiresAt {
			http.Error(w, "code expired", http.StatusGone)
			return
		}
		// A retry of the applied claim may carry rotated trust documents (issuer JWKS, revocations):
		// they replace the stored ones and the runtime is rebuilt on them, never kept stale. A retry
		// from a control-plane instance that is behind carries an older JWKS: it keeps the stored one.
		if s.Claim != nil && !newerTrust(s.Claim.JWKS, req.JWKS) {
			req.JWKS = s.Claim.JWKS
		}
		if s.Claim == nil || !sameSet(s.Claim.JWKS, req.JWKS) || !sameSet(s.Claim.Revocations, req.Revocations) {
			if err := validateClaim(s.Config, req); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			s.Claim = &req
			s.ClaimHash = hash
			s.RuntimeReady = false
			if err := save(dir, s); err != nil {
				if observe != nil {
					observe(r.Context(), "selfhost_claim", err)
				}
				http.Error(w, "could not persist claim; retry same claim", http.StatusServiceUnavailable)
				return
			}
		}
		applied := !s.RuntimeReady
		if applied {
			if err := applyClaim(r.Context(), dir, &s); err != nil {
				if observe != nil {
					observe(r.Context(), "selfhost_claim", err)
				}
				http.Error(w, "claim saved; runtime configuration incomplete; retry same claim", http.StatusServiceUnavailable)
				return
			}
		}
		respond(w, s.Receipt)
		if applied && onClaim != nil {
			onClaim()
		}
	})
	return mux
}

// claimHash is what a retry of a claim must repeat: all of it but the trust documents, which may have been rotated.
func claimHash(claim ClaimRequest) string {
	claim.JWKS, claim.Revocations = nil, nil
	b, _ := json.Marshal(claim)
	sum := sha256.Sum256(b)
	return encoding.EncodeToString(sum[:])
}

func authorized(r *http.Request, s state) bool {
	value := r.Header.Get("Authorization")
	if !strings.HasPrefix(value, "Bearer ") {
		return false
	}
	secret, err := encoding.DecodeString(strings.TrimPrefix(value, "Bearer "))
	if err != nil || len(secret) != 32 {
		return false
	}
	hash := sha256.Sum256(secret)
	expected, err := encoding.DecodeString(s.SecretHash)
	return err == nil && subtle.ConstantTimeCompare(hash[:], expected) == 1
}

// maxInspectBodyBytes bounds InspectRequest, which carries only a 16-64 byte nonce.
const maxInspectBodyBytes = 4 << 10

func decode(w http.ResponseWriter, r *http.Request, v any, limit int64) error {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	defer r.Body.Close()
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	err := d.Decode(v)
	if err == nil {
		var extra any
		if d.Decode(&extra) != io.EOF {
			err = errors.New("extra JSON")
		}
	}
	if err != nil {
		http.Error(w, "invalid claim request", 400)
	}
	return err
}
func respond(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

// sameSet compares two documents as the sets they are: formatting, object key order and list order
// (the state file re-indents; the control plane lists in query order) do not make them different.
func sameSet(a, b json.RawMessage) bool { return bytes.Equal(a, b) || canonical(a) == canonical(b) }

func canonical(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return string(raw)
	}
	var normalize func(any) any
	normalize = func(v any) any {
		switch v := v.(type) {
		case []any:
			encoded := make([]string, len(v))
			for i := range v {
				b, _ := json.Marshal(normalize(v[i]))
				encoded[i] = string(b)
			}
			slices.Sort(encoded)
			out := make([]any, len(encoded))
			for i, e := range encoded {
				out[i] = json.RawMessage(e)
			}
			return out
		case map[string]any:
			for k := range v {
				v[k] = normalize(v[k])
			}
		}
		return v
	}
	b, _ := json.Marshal(normalize(v))
	return string(b)
}

// newerTrust reports whether a retry's JWKS tells the installation something its stored one does not: a
// key published or an id withdrawn that it lacks. A retry that only repeats the stored document, or
// lists a key the stored one already withdrew, is older (TUF: a client never accepts older metadata;
// shared/jwks.Trust never re-trusts a withdrawn id) and would restart the components on a document that
// re-trusts it. An unreadable retry counts as newer so validateClaim refuses it.
func newerTrust(stored, retry json.RawMessage) bool {
	storedKeys, storedWithdrawn, ok := trustIDs(stored)
	retryKeys, retryWithdrawn, retryOK := trustIDs(retry)
	if !ok || !retryOK {
		return true
	}
	novel := false
	for id := range retryKeys {
		if storedWithdrawn[id] {
			return false
		}
		novel = novel || !storedKeys[id]
	}
	for id := range retryWithdrawn {
		novel = novel || !storedWithdrawn[id]
	}
	return novel
}

func trustIDs(raw json.RawMessage) (keys, withdrawn map[string]bool, ok bool) {
	var doc struct {
		Keys      []struct{ Kid string }
		Withdrawn []string `json:"withdrawn_key_ids"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return nil, nil, false
	}
	keys, withdrawn = map[string]bool{}, map[string]bool{}
	for _, k := range doc.Keys {
		keys[k.Kid] = true
	}
	for _, id := range doc.Withdrawn {
		withdrawn[id] = true
	}
	return keys, withdrawn, true
}

func validateClaim(c Config, r ClaimRequest) error {
	if r.ClaimID == "" || len(r.ClaimID) > 100 || r.ScopeID == "" || len(r.ScopeID) > 100 || (r.ScopeType != "account" && r.ScopeType != "team" && r.ScopeType != "global") {
		return errors.New("invalid claim identity or scope")
	}
	// A Paperboat-run edge cannot start without its route domains (edge config: "route base domain is invalid");
	// the scope is only known here, so refuse the claim instead of leaving an edge that never starts.
	if r.ScopeType == "global" {
		for _, v := range c.Components {
			if v.Capability == "tunnel" && (c.TunnelDomain == "" || c.RuntimeDomain == "") {
				return errors.New("this node was not installed for everyone. Run pbh uninstall --remove-data on it, which deletes its data there, then the install command of the admin panel (Regions, the region, Add node)")
			}
		}
	}
	if err := edgeports.CheckRouteDomains(c.TunnelDomain, c.RuntimeDomain); err != nil {
		return err
	}
	u, err := url.Parse(r.ControlURL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" {
		return errors.New("control URL must be an HTTPS origin")
	}
	if len(r.Components) != len(c.Components) {
		return errors.New("claim must register every installed component")
	}
	installed := map[string]bool{}
	for _, v := range c.Components {
		installed[v.Capability] = true
	}
	seen := map[string]bool{}
	for _, v := range r.Components {
		if !installed[v.Capability] || seen[v.Capability] || v.InstallationID == "" || v.NodeID == "" || v.NodeGeneration == 0 || len(v.RuntimeCredential) < 32 || len(v.RuntimeCredential) > 4096 {
			return errors.New("invalid registered component")
		}
		seen[v.Capability] = true
		if v.Capability == "tunnel" && (v.UsageKeyID == "" || v.EdgePool == "" || !json.Valid(r.Revocations)) {
			return errors.New("tunnel claim requires usage identity, edge pool, and revocations")
		}
	}
	var jwks struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if json.Unmarshal(r.JWKS, &jwks) != nil || len(jwks.Keys) == 0 {
		return errors.New("claim requires issuer signing keys")
	}
	return nil
}

// endpointIPv6 is this host's first public IPv6 address, "" without one; the control plane checks that it reaches us.
func endpointIPv6() string {
	addresses, _ := net.InterfaceAddrs()
	for _, address := range addresses {
		if network, ok := address.(*net.IPNet); ok && network.IP.To4() == nil && network.IP.IsGlobalUnicast() && !network.IP.IsPrivate() {
			return network.IP.String()
		}
	}
	return ""
}

func applyClaim(ctx context.Context, dir string, s *state) error {
	key, err := privateKey(*s)
	if err != nil {
		return err
	}
	var usage ed25519.PrivateKey
	if s.UsagePrivateKey != "" {
		b, e := encoding.DecodeString(s.UsagePrivateKey)
		if e != nil || len(b) != ed25519.PrivateKeySize {
			return errors.New("invalid usage key")
		}
		usage = ed25519.PrivateKey(b)
	}
	receipt := Receipt{ClaimID: s.Claim.ClaimID, ScopeType: s.Claim.ScopeType, ScopeID: s.Claim.ScopeID, InstallationKey: encoding.EncodeToString(key.Public().(ed25519.PublicKey))}
	for _, registered := range s.Claim.Components {
		var comp Component
		for _, v := range s.Config.Components {
			if v.Capability == registered.Capability {
				comp = v
			}
		}
		listenHost, _, _ := net.SplitHostPort(s.Config.Listen)
		setup := Setup{ScopeType: s.Claim.ScopeType, ListenHost: listenHost, ControlURL: s.Claim.ControlURL, Name: s.Config.Name, Capability: comp.Capability, EndpointHost: s.Config.EndpointHost, Region: comp.Region, FailureDomain: comp.FailureDomain, TCPPort: comp.TCPPort, QUICPort: comp.QUICPort, TLSCert: filepath.Join(dir, "tls.crt"), TLSKey: filepath.Join(dir, "tls.key"), ControlCA: s.Config.ControlCA, TunnelDomain: s.Config.TunnelDomain, RuntimeDomain: s.Config.RuntimeDomain, BrowserAccess: s.Config.BrowserAccess, BrowserLoginOrigin: s.Config.BrowserLoginOrigin, WithEdge: s.runs("tunnel"), PublicHTTPS: s.installs("tunnel") && !s.runs("tunnel")}
		componentDir := filepath.Join(dir, comp.Capability)
		if err := ExportRuntime(ctx, componentDir, setup, registered.Registration, usage, s.Claim.JWKS, s.Claim.Revocations); err != nil {
			return err
		}
		receipt.Components = append(receipt.Components, ReceiptComponent{Capability: comp.Capability, InstallationID: registered.InstallationID, NodeID: registered.NodeID, NodeGeneration: registered.NodeGeneration})
	}
	receipt.Signature = sign(key, receipt)
	s.Receipt = &receipt
	s.RuntimeReady = true
	return save(dir, *s)
}

func listenTCP(address string) (net.Listener, error) { return net.Listen("tcp", address) }

// serve binds the claim address through listen, so a test hands over the listener it already holds.
func serve(ctx context.Context, dir string, listen func(string) (net.Listener, error), onClaim func(), observe func(context.Context, string, error)) error {
	lock, err := lockState(dir)
	if err != nil {
		return err
	}
	s, err := load(dir)
	if err == nil && s.Claim != nil {
		err = applyClaim(ctx, dir, &s)
	}
	lock.Close()
	if err != nil {
		return err
	}
	if s.RuntimeReady && onClaim != nil {
		onClaim()
	}
	cert, err := TLSCertificate(dir)
	if err != nil {
		return err
	}
	listener, err := listen(s.Config.Listen)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: claimServerHandler(dir, onClaim, observe), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 20 * time.Second, IdleTimeout: 15 * time.Second, MaxHeaderBytes: 8 << 10, TLSConfig: liveTLSConfig(dir, cert), BaseContext: func(net.Listener) context.Context { return ctx },
		ErrorLog: log.New(strangerHandshakes{os.Stderr}, "", log.LstdFlags)}
	done := make(chan error, 1)
	go func() { defer safego.Report(); done <- srv.ServeTLS(listener, "", "") }()
	return awaitServe(ctx, srv, done)
}

// strangerHandshakes drops what net/http writes for a handshake somebody on the internet broke off or never meant.
type strangerHandshakes struct{ next io.Writer }

func (w strangerHandshakes) Write(line []byte) (int, error) {
	if bytes.Contains(line, []byte("http: TLS handshake error")) {
		return len(line), nil
	}
	return w.next.Write(line)
}

// claimServerHandler is Handler with its end lines. A 5xx the handler did not observe itself is observed once.
func claimServerHandler(dir string, onClaim func(), observe func(context.Context, string, error)) http.Handler {
	options := httpaccess.Options{Server: "selfhost_claim"}
	if observe == nil {
		return httpaccess.Wrap(options, Handler(dir, onClaim, nil))
	}
	options.Report = func(ctx context.Context, failure httpaccess.Failure) { observe(ctx, "http_5xx", failure) }
	return httpaccess.Wrap(options, Handler(dir, onClaim, func(ctx context.Context, definition string, err error) {
		httpaccess.MarkReported(ctx)
		observe(ctx, definition, err)
	}))
}

// awaitServe returns when ServeTLS ends or ctx does. A real ServeTLS error that arrives together with the
// cancel is still the answer, since select picks between ready cases at random.
func awaitServe(ctx context.Context, srv *http.Server, done <-chan error) error {
	select {
	case err := <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := srv.Shutdown(shutdown)
		if err != nil {
			srv.Close()
		}
		if served := <-done; err == nil && !errors.Is(served, http.ErrServerClosed) {
			err = served
		}
		return err
	}
}
func RuntimeReady(dir string) (bool, error) { s, err := load(dir); return s.RuntimeReady, err }

// ComponentDirectories are the state directories of the capabilities the installation runs.
func ComponentDirectories(dir string) ([]string, error) {
	s, err := load(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, c := range s.Config.Components {
		if s.runs(c.Capability) {
			out = append(out, filepath.Join(dir, c.Capability))
		}
	}
	return out, nil
}

// SetRoles stores which of the installed capabilities run and rebuilds the runtime for it; the supervisor (RunWithLauncher)
// follows once its roles channel says so. It reports whether anything changed.
func SetRoles(dir string, tunnels, relay bool) (bool, error) {
	lock, err := lockState(dir)
	if err != nil {
		return false, err
	}
	defer lock.Close()
	s, err := load(dir)
	if err != nil || s.Claim == nil {
		return false, err
	}
	var off []string
	for _, role := range []struct {
		capability string
		on         bool
	}{{"relay", relay}, {"tunnel", tunnels}} {
		if !role.on && s.installs(role.capability) {
			off = append(off, role.capability)
		}
	}
	if slices.Equal(off, s.Off) {
		return false, nil
	}
	s.Off = off
	err = applyClaim(context.Background(), dir, &s)
	return err == nil, err // a half-written runtime is not followed; the next call writes it again
}

// RemoveLocal deletes only files beneath a protected, stopped installation directory.
func RemoveLocal(dir string) error {
	lock, err := lockState(dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	_, err = load(dir)
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

func liveTLSConfig(dir string, initial tls.Certificate) *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS13, GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		next, err := TLSCertificate(dir)
		if err != nil {
			return &initial, nil
		}
		return &next, nil
	}}
}
