package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/edgeports"
)

// The edge guard is the kernel's per-address connection limit on the public edge ports: it drops a source
// opening more than 100 connections a second (burst 200) and resets one holding more than 512 (4096 next
// to a self-hosted server, where a whole office shares one address). IPv4 counts whole, IPv6 by /64, and
// only on public interfaces (those with a default route). pbh owns one nftables table, applied on install
// and every service start (rules do not survive a reboot) and deleted on uninstall. UDP is limited by the edge.
// A packet to a port of the public UDP range where nothing listens is dropped: accepted, it leaves a
// conntrack entry, and the containers' NAT then moves their connection with that peer to another port.
// "socket transparent { 0, 1 }" matches any socket (kernel 4.19, nft 0.9.0); "socket wildcard" needs a
// newer nft, and an older one refuses the whole file, the TCP limits with it.

const edgeGuardTable = "paperboat_edge_guard"

// edgeGuardRules replaces the table atomically: the empty declaration makes the delete safe when
// the table is absent, and nft applies the file as one transaction. public names the interfaces
// whose traffic is limited; it must not be empty.
func edgeGuardRules(public []string, office bool) string {
	held := 512
	if office {
		held = 4096
	}
	quoted := make([]string, len(public))
	for i, name := range public {
		quoted[i] = `"` + name + `"`
	}
	return fmt.Sprintf(`table inet %[1]s {}
delete table inet %[1]s
table inet %[1]s {
	set new4 { type ipv4_addr; flags dynamic, timeout; timeout 1m; size 65536; }
	set new6 { type ipv6_addr; flags dynamic, timeout; timeout 1m; size 65536; }
	set held4 { type ipv4_addr; flags dynamic; size 65536; }
	set held6 { type ipv6_addr; flags dynamic; size 65536; }
	chain input {
		type filter hook input priority filter - 10; policy accept;
		iifname != { %[4]s } accept
		udp dport %[2]d-%[3]d ct state new socket transparent { 0, 1 } accept
		udp dport %[2]d-%[3]d ct state new drop
		tcp dport { 443, %[5]d-%[6]d, %[2]d-%[3]d } ct state new jump edge_new
		udp dport { 443, %[5]d-%[6]d } ct state new jump edge_new
	}
	chain edge_new {
		add @new4 { ip saddr limit rate over 100/second burst 200 packets } drop
		add @new6 { ip6 saddr and ffff:ffff:ffff:ffff:: limit rate over 100/second burst 200 packets } drop
		meta l4proto tcp add @held4 { ip saddr ct count over %[7]d } reject with tcp reset
		meta l4proto tcp add @held6 { ip6 saddr and ffff:ffff:ffff:ffff:: ct count over %[7]d } reject with tcp reset
	}
}
`, edgeGuardTable, edgeports.PublicTCPMin, edgeports.PublicTCPMax, strings.Join(quoted, ", "), edgeports.NodeMin, edgeports.NodeMax, held)
}

// publicInterfaces names the interfaces that carry a default route (IPv4 or IPv6), the ones public
// traffic arrives on. Names outside the kernel's interface-name characters are skipped.
func publicInterfaces(ctx context.Context, run commander) []string {
	var names []string
	for _, family := range []string{"-4", "-6"} {
		out, err := run(ctx, "ip", family, "-o", "route", "show", "default")
		if err != nil {
			continue
		}
		for _, line := range strings.Split(out, "\n") {
			fields := strings.Fields(line)
			for i := 0; i+1 < len(fields); i++ {
				if fields[i] != "dev" {
					continue
				}
				name, _, _ := strings.Cut(fields[i+1], "@")
				if validInterfaceName(name) && !slices.Contains(names, name) {
					names = append(names, name)
				}
			}
		}
	}
	return names
}

func validInterfaceName(name string) bool {
	if name == "" || len(name) > 15 {
		return false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

// applyEdgeGuard loads the guard table. Without nft, or without a public interface to limit, it
// applies nothing and says why, with no error.
func applyEdgeGuard(ctx context.Context, run commander, paths hostPaths) (skipped string, err error) {
	public := publicInterfaces(ctx, run)
	if len(public) == 0 {
		return "no interface carries a default route, so pbh cannot tell which traffic is public", nil
	}
	if err := os.WriteFile(paths.guard, []byte(edgeGuardRules(public, paths.office)), 0o600); err != nil {
		return "", err
	}
	if _, err := run(ctx, "nft", "-f", paths.guard); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return "nftables (nft) is not installed; install it and run this command again", nil
		}
		return "", err
	}
	return "", nil
}

// requireNft refuses an edge host without nftables, with the fix doctor names.
func requireNft() error {
	if _, err := exec.LookPath("nft"); err != nil {
		return commandError("per-address connection limits need nftables, which is not installed; install nftables and run this command again")
	}
	return nil
}

func removeEdgeGuard(ctx context.Context, run commander) error {
	if !edgeGuardPresent(ctx, run) {
		return nil
	}
	_, err := run(ctx, "nft", "delete", "table", "inet", edgeGuardTable)
	return err
}

func edgeGuardPresent(ctx context.Context, run commander) bool {
	_, err := run(ctx, "nft", "list", "table", "inet", edgeGuardTable)
	return err == nil
}

// setupEdgeGuard applies the guard on install and records it; a host without nft is told what it
// misses rather than failing the install.
func setupEdgeGuard(ctx context.Context, run commander, paths hostPaths, record *hostnetRecord, out io.Writer) error {
	skipped, err := applyEdgeGuard(ctx, run, paths)
	if err != nil {
		return fmt.Errorf("%w: %w", commandError("applying the per-address connection limits failed; check that nftables works and run this command again"), err)
	}
	record.Guard = skipped == ""
	if record.Guard {
		fmt.Fprintln(out, "Per-address connection limits: on")
	} else {
		fmt.Fprintln(out, "Per-address connection limits: off, "+skipped)
	}
	return nil
}
