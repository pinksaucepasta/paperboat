// Package privatedomain proves that a domain is a workspace's private one before a computer or a phone answers names under it and
// signs certificates for them: a server's word alone never makes another site's names ours.
package privatedomain

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
)

// Resolvers are two independent operators asked over HTTPS at their addresses, so neither the local network's DNS nor our
// server alone can make a domain private here. They are asked about a random name under the domain, never about a machine. Tests
// replace them.
var Resolvers = []string{"https://1.1.1.1/dns-query", "https://8.8.8.8/dns-query"}

// CheckTimeout is below the machine guard's guardCallBudget, the daemon's wait for a certificate.
const CheckTimeout = 4 * time.Second

var gatewayAddr = netip.MustParseAddr(splitdns.BrowserGatewayIP)

// ServerKnows asks the deployment's server whether name is under a private domain it verified and leads to the computer that asks.
type ServerKnows func(ctx context.Context, name string) (bool, error)

// Check reports whether domain is a workspace's private domain: every random name under it leads to the computer that
// asks, its ownership record is there, and our server verified that record for a workspace.
func Check(ctx context.Context, server ServerKnows, domain string) (bool, error) {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return false, err
	}
	name := hex.EncodeToString(random[:]) + "." + domain
	checks := []func(context.Context) (bool, error){func(ctx context.Context) (bool, error) { return server(ctx, name) }}
	for _, resolver := range Resolvers {
		checks = append(checks, func(ctx context.Context) (bool, error) { return resolverAgrees(ctx, resolver, name, domain) })
	}
	return AllAgree(ctx, checks)
}

// AllAgree runs checks at once. One no is a no; otherwise one without an answer leaves it open (error).
func AllAgree(ctx context.Context, checks []func(context.Context) (bool, error)) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, CheckTimeout)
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

// resolverAgrees asks one public resolver: name is the computer's address and nothing else, and domain has an ownership record.
func resolverAgrees(ctx context.Context, resolver, name, domain string) (bool, error) {
	transport := &http.Transport{TLSHandshakeTimeout: CheckTimeout, ForceAttemptHTTP2: true} // no proxy: asked directly
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: CheckTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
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
