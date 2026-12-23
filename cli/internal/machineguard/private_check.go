//go:build linux || darwin || windows

package machineguard

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
)

// publicResolvers are two independent operators asked over HTTPS at their addresses, so neither the local network's DNS nor our
// server alone can make a domain private here. They are asked about a random name under the domain, never about a machine.
var publicResolvers = []string{"https://1.1.1.1/dns-query", "https://8.8.8.8/dns-query"}

// privateCheckTimeout is below guardCallBudget, the daemon's wait for a certificate.
const privateCheckTimeout = 4 * time.Second

var gatewayAddr = netip.MustParseAddr(splitdns.BrowserGatewayIP)

// checkPrivateDomain reports whether domain is a workspace's private domain: every random name under it leads to the computer that
// asks, its ownership record is there, and our server verified that record for a workspace.
func checkPrivateDomain(ctx context.Context, controlURL, domain string) (bool, error) {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return false, err
	}
	name := hex.EncodeToString(random[:]) + "." + domain
	checks := []func(context.Context) (bool, error){func(ctx context.Context) (bool, error) { return serverKnowsName(ctx, controlURL, name) }}
	for _, resolver := range publicResolvers {
		checks = append(checks, func(ctx context.Context) (bool, error) { return resolverAgrees(ctx, resolver, name, domain) })
	}
	return allAgree(ctx, checks)
}

// checkPrivateName reports whether name leads to this computer in public DNS, as our server sees it, and on this network.
// Only our server and the computer's own resolver learn the name.
func checkPrivateName(ctx context.Context, controlURL, name string) (bool, error) {
	return allAgree(ctx, []func(context.Context) (bool, error){
		func(ctx context.Context) (bool, error) { return serverKnowsName(ctx, controlURL, name) },
		func(ctx context.Context) (bool, error) { return NameLeadsHere(ctx, name) },
	})
}

// allAgree runs checks at once. One no is a no; otherwise one without an answer leaves it open (error).
func allAgree(ctx context.Context, checks []func(context.Context) (bool, error)) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, privateCheckTimeout)
	defer cancel()
	type result struct {
		yes bool
		err error
	}
	results := make(chan result, len(checks))
	for _, check := range checks {
		go func() {
			yes, err := check(ctx)
			results <- result{yes, err}
		}()
	}
	var failed error
	for range checks {
		r := <-results
		if r.err == nil && !r.yes {
			return false, nil
		}
		failed = errors.Join(failed, r.err)
	}
	return failed == nil, failed
}

func serverKnowsName(ctx context.Context, controlURL, name string) (bool, error) {
	serverURL, err := config.NormalizeServerURL(controlURL)
	if err != nil {
		return false, err
	}
	return api.New(serverURL, config.Credential{}, &http.Client{Timeout: privateCheckTimeout}).CheckPrivateName(ctx, name)
}

// NameLeadsHere asks the resolver this computer's programs use whether name is this computer. An IPv6-only network answers with the address inside its own
// prefix (RFC 6052), which still leads nowhere else.
func NameLeadsHere(ctx context.Context, name string) (bool, error) {
	addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", name+".")
	if missing := (*net.DNSError)(nil); errors.As(err, &missing) && missing.IsNotFound {
		return false, nil
	}
	return err == nil && onlyGateway(addresses), err
}

func onlyGateway(addresses []netip.Addr) bool {
	want := gatewayAddr.As4()
	for _, address := range addresses {
		if raw := address.Unmap().AsSlice(); !bytes.Equal(raw[len(raw)-4:], want[:]) {
			return false
		}
	}
	return len(addresses) > 0
}

// resolverAgrees asks one public resolver: name is the computer's address and nothing else, and domain has an ownership record.
func resolverAgrees(ctx context.Context, resolver, name, domain string) (bool, error) {
	transport := &http.Transport{TLSHandshakeTimeout: privateCheckTimeout, ForceAttemptHTTP2: true} // no proxy: asked directly
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: privateCheckTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	addresses, err := queryResolver(ctx, client, resolver, name, dnsmessage.TypeA)
	if err != nil || len(addresses) != 1 {
		return false, err
	}
	if a, ok := addresses[0].Body.(*dnsmessage.AResource); !ok || netip.AddrFrom4(a.A) != gatewayAddr {
		return false, nil
	}
	if others, err := queryResolver(ctx, client, resolver, name, dnsmessage.TypeAAAA); err != nil || len(others) != 0 {
		return false, err
	}
	owner, err := queryResolver(ctx, client, resolver, "_paperboat."+domain, dnsmessage.TypeCNAME)
	if err != nil || len(owner) == 0 {
		return false, err
	}
	_, delegated := owner[0].Body.(*dnsmessage.CNAMEResource)
	return delegated, nil
}

// queryResolver is one DNS query over HTTPS (RFC 8484): every answer record, none when the name does not exist.
func queryResolver(ctx context.Context, client *http.Client, resolver, name string, qtype dnsmessage.Type) ([]dnsmessage.Resource, error) {
	qname, err := dnsmessage.NewName(name + ".")
	if err != nil {
		return nil, err
	}
	question := dnsmessage.Question{Name: qname, Type: qtype, Class: dnsmessage.ClassINET}
	query := dnsmessage.Message{Header: dnsmessage.Header{RecursionDesired: true}, Questions: []dnsmessage.Question{question}}
	packed, err := query.Pack()
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, resolver, bytes.NewReader(packed))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/dns-message")
	request.Header.Set("Accept", "application/dns-message")
	reply, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer reply.Body.Close()
	body, err := io.ReadAll(io.LimitReader(reply.Body, 4<<10))
	if err != nil {
		return nil, err
	}
	if reply.StatusCode != http.StatusOK || reply.Header.Get("Content-Type") != "application/dns-message" {
		return nil, fmt.Errorf("public DNS resolver answered HTTP %d", reply.StatusCode)
	}
	var answer dnsmessage.Message
	if err := answer.Unpack(body); err != nil {
		return nil, fmt.Errorf("public DNS resolver answered an unreadable message: %w", err)
	}
	if !answer.Response || answer.Truncated || len(answer.Questions) != 1 || answer.Questions[0].Type != qtype || !strings.EqualFold(answer.Questions[0].Name.String(), qname.String()) {
		return nil, errors.New("public DNS resolver answered another question")
	}
	if answer.RCode != dnsmessage.RCodeSuccess && answer.RCode != dnsmessage.RCodeNameError {
		return nil, fmt.Errorf("public DNS resolver answered %s", answer.RCode)
	}
	return answer.Answers, nil
}
