package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

func TestAFailedRenewalSaysUntilWhenItWorks(t *testing.T) {
	ends := time.Now().Add(13 * 24 * time.Hour).UTC().Truncate(time.Second)
	domain := api.TunnelDomain{State: "ready"}
	domain.Certificate.State, domain.Certificate.ExpiresAt = "failed", &ends
	domain.Certificate.Failure = map[string]any{"message": "Getting a certificate failed."}
	if got, want := tunnelCertificateText(domain), "Renewal failed. Works until "+ends.Format(time.RFC3339)+". Getting a certificate failed."; got != want {
		t.Fatalf("text = %q, want %q", got, want)
	}
	domain.State = "tls_error"
	if got := tunnelCertificateText(domain); got != "Certificate failed. Getting a certificate failed." {
		t.Fatalf("no serving certificate: %q", got)
	}
	held := api.WorkspaceDomain{}
	held.Certificate.State, held.Certificate.ExpiresAt = "ready", ends.Format(time.RFC3339)
	held.Certificate.Failure = &api.WorkspaceDomainFailure{Message: "Getting a certificate failed."}
	var b strings.Builder
	writeDomainCertificate(&b, held)
	if !strings.HasPrefix(b.String(), "Certificate: Renewal failed. Works until "+held.Certificate.ExpiresAt) {
		t.Fatalf("output = %q", b.String())
	}
}

func TestWorkspaceDomainOutputListsRecordsStatusAndUses(t *testing.T) {
	d := api.WorkspaceDomain{ID: "wsd_0123456789ab", Hostname: "dev.example.com", State: "pending_dns",
		DNSFailure: &api.WorkspaceDomainFailure{Code: "dns_not_found", Message: "No CNAME at _acme-challenge.dev.example.com yet."},
		Records: []api.WorkspaceDomainRecord{
			{Name: "_acme-challenge.dev.example.com", Type: "CNAME", Value: "dev.example.com.0123456789abcdef0123.challenges.example.test", Purpose: "verification", Required: true},
			{Name: "*.dev.example.com", Type: "CNAME", Value: "own-0123456789abcdef0123456789abcdef.tunnels.example.test", Purpose: "routing", Required: true, Note: "This record is proxied by Cloudflare. Set it to DNS only (gray cloud)."},
			{Name: "eu.dev.example.com", Type: "CNAME", Value: "own-eu-1a2b3c4d.tunnels.example.test", Purpose: "region_routing"},
			{Name: "dev.example.com", Type: "ANAME", Value: "own-0123456789abcdef0123456789abcdef.tunnels.example.test", Purpose: "apex_routing", ApexNote: "dev.example.com is connected."},
		},
		UsedBy: []api.WorkspaceDomainUse{{Kind: "tunnel", ID: "tun_1", Name: "web", Hostname: "app.dev.example.com", DomainBindingID: "tdm_1"}}}
	command := domainShowCommandV1()
	var out bytes.Buffer
	command.SetOut(&out)
	if err := writeWorkspaceDomain(command, d, "note"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"waiting for DNS", "No CNAME at", "_acme-challenge.dev.example.com\tCNAME\tdev.example.com.0123456789abcdef0123.challenges.example.test\t(required: proves", "*.dev.example.com\tCNAME", "This record is proxied by Cloudflare. Set it to DNS only (gray cloud).", "eu.dev.example.com\tCNAME\town-eu-1a2b3c4d.tunnels.example.test\t(for your TCP and UDP tunnels on your own nodes", "optional: only to serve dev.example.com", "dev.example.com is connected.", "app.dev.example.com\tweb", "note"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("output missing %q:\n%s", want, out.String())
		}
	}
	private := api.WorkspaceDomain{ID: "wsd_0123456789ab", Hostname: "home.example.com", State: "verified", Purpose: api.DomainForPrivate,
		Records: []api.WorkspaceDomainRecord{{Name: "*.home.example.com", Type: "A", Value: "127.100.0.1", Purpose: "private_access", Required: true}}}
	private.Certificate.State = "not_applicable"
	out.Reset()
	if err := writeWorkspaceDomain(command, private, ""); err != nil {
		t.Fatal(err)
	}
	if text := out.String(); !strings.Contains(text, "For: private access") || strings.Contains(text, "ertificate") || !strings.Contains(text, "*.home.example.com\tA\t127.100.0.1\t(required: sends") {
		t.Fatalf("a private domain:\n%s", text)
	}
	if err := workspaceDomainInUse(d); err == nil || !strings.Contains(err.Error(), "app.dev.example.com (tunnel web)") {
		t.Fatalf("in-use error = %v", err)
	}
	// A TCP or UDP tunnel uses the domain without a hostname of its own: there is nothing to remove, only the tunnel to delete.
	port := api.WorkspaceDomain{Hostname: "dev.example.com", UsedBy: []api.WorkspaceDomainUse{{Kind: "tunnel", Name: "game", Hostname: "eu.dev.example.com"}}}
	if err := workspaceDomainInUse(port); err == nil || !strings.Contains(err.Error(), "delete its TCP and UDP tunnels (pb tunnel delete <tunnel>) first") || strings.Contains(err.Error(), "domain remove") {
		t.Fatalf("in-use error for a port = %v", err)
	}
	const waitingNote = "None of your own nodes can be reached from the internet yet, so the records that send visitors to them are not listed."
	waiting := api.WorkspaceDomain{ID: "wsd_0123456789ab", Hostname: "own.example.test", State: "verified", RoutingNote: waitingNote,
		Records: []api.WorkspaceDomainRecord{
			{Name: "_acme-challenge.own.example.test", Type: "CNAME", Value: "own.example.test.0123456789abcdef0123.challenges.example.test", Purpose: "verification", Required: true},
			{Name: "eu.own.example.test", Type: "CNAME", Value: "own-eu-1a2b3c4d.tunnels.example.test", Purpose: "region_routing"},
		}}
	waiting.Certificate.State = "ready"
	out.Reset()
	if err := writeWorkspaceDomain(command, waiting, ""); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	verifIdx, noteIdx, regionIdx := strings.Index(text, "_acme-challenge.own.example.test"), strings.Index(text, waitingNote), strings.Index(text, "eu.own.example.test")
	if verifIdx < 0 || noteIdx <= verifIdx || regionIdx <= noteIdx {
		t.Fatalf("routing note not printed between verification and region records:\n%s", text)
	}
}

func TestDomainCommandTree(t *testing.T) {
	var names []string
	for _, c := range domainCobraCommand().Commands() {
		names = append(names, c.Name())
	}
	if strings.Join(names, ",") != "add,list,remove,show,verify" {
		t.Fatalf("pb domain subcommands = %v", names)
	}
}
