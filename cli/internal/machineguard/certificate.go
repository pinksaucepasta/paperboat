//go:build linux || darwin || windows

package machineguard

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

type cachedCertificate struct {
	bundle  *CertificateBundle
	renewAt time.Time
}

// leafRequest is what one certificate request may get. Every name exists under the local access domain (local); a private domain
// is a second ending of the same names, so local decides what this connection serves and signs which names are signed.
type leafRequest struct {
	local, domain string
	signs         string // domain, or the private domain
	alias         string // the machine or top-level label; "" for the bare domain
	key           string
	names         []string
}

func (r leafRequest) private() bool { return r.signs != r.domain }

func newLeafRequest(hostname, domain, private string) (leafRequest, error) {
	r := leafRequest{local: hostname, domain: domain, signs: domain}
	if private != "" {
		r.signs, r.local = private, strings.TrimSuffix(hostname, private)+domain
	}
	if r.local == domain {
		// The bare domain carries the local access page; it names no machine, so its certificate covers only itself.
		r.key, r.names = domain, []string{domain}
		return r, nil
	}
	// <port>.<service>.<machine>: the service's own wildcard covers its ports; its name must be this connection's
	// alias like any machine name.
	service, _, servicePort := splitdns.ParseServicePortHostname(r.local, domain)
	if servicePort {
		r.local = service
	}
	var err error
	var label string
	if r.alias, label, err = splitdns.ParseBrowserHostname(r.local, domain); err != nil {
		return r, err
	}
	machine := r.alias + "." + r.signs
	r.key, r.names = machine, []string{"*." + r.signs, "*." + machine}
	if r.private() {
		r.names[0] = machine // never the wildcard of the user's own domain: it has names that are not Paperboat's
	}
	if app, device, deep := strings.Cut(label, "."); deep && !servicePort { // <app>.<device>.<machine>: the device's own wildcard covers it
		service, servicePort = strings.TrimPrefix(r.local, app+"."), device != ""
	}
	if servicePort {
		r.key = strings.TrimSuffix(service, domain) + r.signs
		r.names = append(r.names, "*."+r.key)
	}
	return r, nil
}

func (g *guardServer) certificate(ctx context.Context, conn controlConn, owner, hostname string) (*CertificateBundle, error) {
	domain, err := localBrowserDomain(g.cfg.StateDir)
	if err != nil {
		return nil, err
	}
	leaf, err := newLeafRequest(hostname, domain, g.private.covering(owner, hostname))
	if err != nil {
		return nil, err
	}
	if leaf.private() {
		g.mu.Lock()
		authorized := g.leafAuthorized(conn, owner, leaf)
		g.mu.Unlock()
		if !authorized { // nobody is asked about a name this connection does not serve
			return nil, errCertificateRefused
		}
		if err := g.proveName(ctx, owner, leaf.alias+"."+leaf.signs); err != nil {
			return nil, err
		}
	}
	g.mu.Lock()
	if g.certificateGate == nil {
		g.certificateGate = make(chan struct{}, 1)
	}
	gate := g.certificateGate
	g.mu.Unlock()
	select {
	case gate <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-gate }()
	g.mu.Lock()
	if !g.leafAuthorized(conn, owner, leaf) {
		g.mu.Unlock()
		return nil, errCertificateRefused
	}
	if g.certificates == nil {
		g.certificates = map[controlConn]map[string]cachedCertificate{}
	}
	if g.certificates[conn] == nil {
		g.certificates[conn] = map[string]cachedCertificate{}
	}
	if cached, ok := g.certificates[conn][leaf.key]; ok && time.Now().Before(cached.renewAt) {
		g.mu.Unlock()
		return cached.bundle, nil
	}
	if len(g.certificates[conn]) >= maxCachedCertificates {
		g.pruneCertificates(conn, owner)
	}
	ca := g.ca
	g.mu.Unlock()
	if ca == nil {
		return nil, errors.New("local browser CA is not ready; retry Paperboat installation")
	}
	certificate, key, err := ca.IssueCertificateFor(leaf.signs, leaf.names)
	if err != nil {
		return nil, err
	}
	crl, err := ca.RevocationList(time.Now())
	if err != nil {
		return nil, err
	}
	if g.publishCRL != nil {
		if err := g.publishCRL(crl); err != nil {
			slog.Warn("local revocation list was not published; Windows TLS clients need port 80 to fetch it", "error", err)
		}
	}
	bundle := &CertificateBundle{CertificatePEM: certificate, PrivateKeyPEM: key, RootCAPEM: ca.CertPEM(), RevocationListDER: crl}
	renewAt, err := certificateRenewAt(bundle, time.Now())
	if err != nil {
		return nil, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !g.leafAuthorized(conn, owner, leaf) || leaf.private() && g.private.covering(owner, hostname) != leaf.signs {
		return nil, errors.New("protected browser alias was withdrawn during signing")
	}
	if g.certificates[conn] == nil {
		g.certificates[conn] = map[string]cachedCertificate{}
	}
	if _, cached := g.certificates[conn][leaf.key]; cached || len(g.certificates[conn]) < maxCachedCertificates {
		g.certificates[conn][leaf.key] = cachedCertificate{bundle: bundle, renewAt: renewAt}
	}
	if leaf.private() {
		slog.Info("signed a certificate for a private domain", "user", owner, "domain", leaf.signs, "names", leaf.names, "renewed_by", renewAt)
	}
	return bundle, nil
}

var errCertificateRefused = errors.New("certificate requires an owned protected HTTPS gateway and current alias")

// leafAuthorized requires the registry lock: conn serves leaf's name now.
func (g *guardServer) leafAuthorized(conn controlConn, owner string, leaf leafRequest) bool {
	if leaf.alias == "" {
		return g.ownsHTTPSGateway(conn, owner) // the page lists only what this owner's own gateway routes
	}
	if !g.certificateAuthorizedDomain(conn, owner, leaf.alias, leaf.domain) {
		return false
	}
	_, label, err := splitdns.ParseBrowserHostname(leaf.local, leaf.domain)
	if err != nil {
		return false
	}
	return label == "" || browserAliasTarget(g.aliases[conn], leaf.local, leaf.domain) != "" ||
		numericBrowserLabel(label) && g.aliases[conn][leaf.alias+"."+leaf.domain] == splitdns.BrowserGatewayHostname // a port of a LAN host named <alias>
}

// Registry lock held. Trust never authorizes a requested machine or service.
func (g *guardServer) certificateAuthorizedDomain(conn controlConn, owner, alias, domain string) bool {
	if !g.ownsHTTPSGateway(conn, owner) {
		return false
	}
	for name := range g.aliases[conn] {
		if strings.HasSuffix(name, alias+"."+domain) { // cheap first: this runs per certificate over every alias
			if machine, ok := g.certificateAlias(conn, name, domain); ok && machine == alias {
				return true
			}
		}
	}
	return false
}

// ownsHTTPSGateway requires the registry lock.
func (g *guardServer) ownsHTTPSGateway(conn controlConn, owner string) bool {
	if g.closing || g.connections[conn] != owner {
		return false
	}
	for _, lease := range g.leases {
		if lease.owner == conn && lease.uid == owner && lease.hostname == splitdns.BrowserGatewayHostname && lease.ip == splitdns.BrowserGatewayIP && lease.port == 443 {
			return true
		}
	}
	return false
}

// certificateAlias is the machine (or top-level) label a registered alias authorizes a certificate for.
func (g *guardServer) certificateAlias(conn controlConn, name, domain string) (string, bool) {
	machine, label, err := splitdns.ParseBrowserHostname(name, domain)
	if err != nil {
		return "", false
	}
	gatewayTarget := label != "" && g.aliases[conn][name] == splitdns.BrowserGatewayHostname // a port or a LAN service
	return machine, gatewayTarget || label == "" && browserAliasTarget(g.aliases[conn], name, domain) != ""
}

// prepareRoot loads the computer's root, or makes it on the first start.
func prepareRoot(ctx context.Context, state string) (*splitdns.CA, error) {
	directory := filepath.Join(state, "certificates", localRootName)
	if info, err := os.Lstat(directory); err == nil && !info.IsDir() || err != nil && !os.IsNotExist(err) {
		return nil, errors.New("unsafe local browser CA state; preserved")
	}
	if err := protectedDirectory(directory, 0700); err != nil {
		return nil, err
	}
	for _, name := range []string{"rootCA.pem", "rootCA-key.pem", "rootCA.crl"} {
		path := filepath.Join(directory, name)
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, errors.New("unsafe local browser CA state; preserved")
		}
		if err := validateOwnedRootStateFile(path, name, info); err != nil {
			return nil, err
		}
	}
	ca, err := splitdns.LoadOrCreateRoot(directory)
	if err != nil {
		return nil, err
	}
	if _, err := ca.RevocationList(time.Now()); err != nil {
		return nil, err
	}
	excludeFromBackups(ctx, directory)
	return ca, nil
}

// retireHistoricalTrust is the platform removal of superseded roots; tests replace it.
var retireHistoricalTrust = cleanupHistoricalTrustExcept

// trustRoot puts the active root in the platform's trust store; tests replace it.
var trustRoot = installLocalTrust

func (g *guardServer) prepareLocalCA(ctx context.Context) error { return prepareTrust(g, ctx, g.cfg) }

// prepareTrust is prepareLocalCA with cfg's trust prompt setting (Trust asks at the screen); tests replace it.
var prepareTrust = (*guardServer).prepareTrustWith

func (g *guardServer) prepareTrustWith(ctx context.Context, cfg Config) error {
	g.trustMu.Lock() // the start's CA step and a pb trust never interleave
	defer g.trustMu.Unlock()
	_, err := localBrowserDomain(cfg.StateDir)
	if errors.Is(err, ErrBrowserDomainUnset) {
		return nil // nothing to serve yet, so nothing to trust
	}
	if err != nil {
		return err
	}
	ca, err := prepareRoot(ctx, cfg.StateDir)
	if errors.Is(err, splitdns.ErrKeyUnreadable) {
		ca, err = replaceUnreadableRoot(ctx, cfg)
	}
	if err != nil {
		return err
	}
	if err := retireHistoricalTrust(ctx, cfg, ca.CertPEM()); err != nil {
		// Retiring older Paperboat roots is housekeeping: failing to remove one (a keychain that refuses,
		// a browser database in use) must not keep the active root untrusted and local access down.
		slog.Warn("older Paperboat local roots could not be retired", "error", err)
	}
	// The CA is complete once generated; only its system trust may be pending.
	// The control socket is open while this runs (Serve): the CA is published under g.mu.
	g.mu.Lock()
	g.ca = ca
	g.trustReady = false
	g.mu.Unlock()
	if err := trustRoot(ctx, cfg, ca.CertPEM()); err != nil {
		return err
	}
	g.mu.Lock()
	g.trustReady = true
	g.mu.Unlock()
	return nil
}

// replaceUnreadableRoot makes a new root when the stored key was sealed by another computer (a restored backup).
func replaceUnreadableRoot(ctx context.Context, cfg Config) (*splitdns.CA, error) {
	roots, err := uninstallRoots(cfg.StateDir)
	if err != nil {
		return nil, err
	}
	for _, root := range roots {
		if root.suffix != localRootName {
			continue
		}
		if err := errors.Join(removeLocalTrust(ctx, cfg, root.pem), removeOwnedRootState([]ownedRoot{root})); err != nil {
			return nil, err
		}
	}
	return prepareRoot(ctx, cfg.StateDir)
}

func certificateRenewAt(bundle *CertificateBundle, now time.Time) (time.Time, error) {
	leafBlock, _ := pem.Decode(bundle.CertificatePEM)
	rootBlock, _ := pem.Decode(bundle.RootCAPEM)
	if leafBlock == nil || leafBlock.Type != "CERTIFICATE" || rootBlock == nil || rootBlock.Type != "CERTIFICATE" {
		return time.Time{}, errors.New("issued private certificate chain is invalid")
	}
	leaf, err := x509.ParseCertificate(leafBlock.Bytes)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse issued private certificate: %w", err)
	}
	root, err := x509.ParseCertificate(rootBlock.Bytes)
	if err != nil || root.CheckSignatureFrom(root) != nil || leaf.CheckSignatureFrom(root) != nil {
		return time.Time{}, errors.New("issued private certificate chain is invalid")
	}
	renewAt := now.Add(24 * time.Hour)
	if len(bundle.RevocationListDER) > 0 {
		list, err := splitdns.ValidateCRL(root.Raw, bundle.RevocationListDER, now)
		if err != nil {
			return time.Time{}, err
		}
		renewAt = list.NextUpdate.Add(-time.Hour)
	}
	for _, expires := range []time.Time{leaf.NotAfter, root.NotAfter} {
		candidate := expires.Add(-time.Hour)
		if candidate.Before(renewAt) {
			renewAt = candidate
		}
	}
	if !now.Before(renewAt) {
		return time.Time{}, errors.New("issued private certificate chain expires too soon to cache")
	}
	return renewAt, nil
}

// Registry lock held; stale aliases cannot consume the per-connection leaf bound.
func (g *guardServer) pruneCertificates(conn controlConn, owner string) {
	if len(g.certificates[conn]) == 0 {
		return
	}
	domain, err := localBrowserDomain(g.cfg.StateDir)
	private := slices.Collect(maps.Keys(g.private.states(owner)))
	live := map[string]bool{}
	if err == nil && g.ownsHTTPSGateway(conn, owner) {
		for name := range g.aliases[conn] {
			if alias, ok := g.certificateAlias(conn, name, domain); ok {
				for _, ending := range append(private, domain) {
					live[alias+"."+ending] = true
				}
			}
		}
	}
	for key := range g.certificates[conn] {
		if !live[key] {
			delete(g.certificates[conn], key)
		}
	}
}

// trustRecheckTimeout stays below the 2 s a client waits for the guard's status.
const trustRecheckTimeout = time.Second

// recheckTrust asks macOS again about a root that was not trusted at the guard's start: it may have been approved
// since in Keychain Access, with `security` or by a device profile. It only checks (trustRoot without promptTrust).
func (g *guardServer) recheckTrust(ctx context.Context) {
	if !g.trustMu.TryLock() { // the start or a pb trust is at it, maybe waiting for a person
		return
	}
	defer g.trustMu.Unlock()
	g.mu.Lock()
	ca, ready := g.ca, g.trustReady
	g.mu.Unlock()
	if ca == nil || ready {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, trustRecheckTimeout)
	defer cancel()
	if trustRoot(ctx, g.cfg, ca.CertPEM()) != nil {
		return // still pending, as the status says
	}
	g.mu.Lock()
	g.trustReady = true
	g.mu.Unlock()
}

// ErrNotInProcess answers Trust in a process that does not run the machine guard: trust is set up by paperboatd.
var ErrNotInProcess = errors.New("the machine guard runs in the Paperboat service; ask it to set up browser HTTPS trust (pb trust)")

// running is the guard Serve runs in this process (paperboatd's RunInProcess); nil when none.
var running atomic.Pointer[guardServer]

// Trust is `pb trust`: the running guard prepares its local CA again and may ask at the screen for trust (macOS
// keychain prompt; Linux and Windows install trust silently). paperboatd's admin operation calls it. Bounded like
// the guard's own start; an unanswered prompt leaves trust pending (ErrTrustPending), never a silent success.
func Trust(ctx context.Context) error {
	g := running.Load()
	if g == nil {
		return ErrNotInProcess
	}
	cfg := g.cfg
	cfg.promptTrust = true
	trustCtx, cancel := context.WithTimeout(ctx, guardTrustTimeout)
	defer cancel()
	err := prepareTrust(g, trustCtx, cfg)
	if err != nil && ctx.Err() != nil { // the caller's own deadline or cancellation is a failure, never pending
		err = reporting.WithHiddenCause(fmt.Errorf("%v: %w", err, ctx.Err()), err) // %v drops ErrTrustPending; telemetry still sees it
	} else if isTrustPending(err) {
		return err
	}
	if err != nil {
		return fmt.Errorf("prepare local browser trust: %w", err)
	}
	return nil
}
