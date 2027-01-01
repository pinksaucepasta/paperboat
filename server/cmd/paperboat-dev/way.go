package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/edgeports"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// On a cloud server the public address belongs to the cloud, which hands what arrives there to the server's private one. Many
// clouds do not do that for what the server itself, or a container on it, sends to the public address, and the parts of one
// Paperboat reach each other by its public names. While make dev runs, two rules of this computer lead that address straight
// to the private one; nothing that comes from outside meets them.

// publicAddress reports whether address is one of the internet.
func publicAddress(address netip.Addr) bool {
	shared := netip.MustParsePrefix("100.64.0.0/10") // of a provider or a VPN
	return address.Is4() && address.IsGlobalUnicast() && !address.IsPrivate() && !shared.Contains(address)
}

// leadsElsewhere asks public for a word that only this computer says, on the node's port. Another answer comes from another
// computer. No answer says nothing: a cloud that does not lead its server back looks the same as a computer that is closed.
func (s *settings) leadsElsewhere(ctx context.Context, public, own netip.Addr) error {
	number := strconv.Itoa(edgeports.Claim)
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", net.JoinHostPort(own.String(), number))
	if err != nil {
		return fmt.Errorf("tcp port %s on %s is taken; the node needs it: %w", number, own, err)
	}
	defer listener.Close()
	word := rand.Text()
	go func() {
		defer safego.Report()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_, _ = io.WriteString(conn, word)
			_ = conn.Close()
		}
	}()
	if answered, same := says(ctx, net.JoinHostPort(public.String(), number), word); answered && !same {
		return fmt.Errorf("%s leads to %s, and another computer answers there. Make the DNS record  *.%s  A  <the public address of this computer>", s.name("api"), public, s.domain)
	}
	return nil
}

// says reports whether anything takes a connection at address, and whether it says word.
func says(ctx context.Context, address, word string) (answered, same bool) {
	conn, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp", address)
	if err != nil {
		return false, false
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	got := make([]byte, len(word))
	_, err = io.ReadFull(conn, got)
	return true, err == nil && string(got) == word
}

// wayScript adds the rules, or removes them however often they are there.
func wayScript(public, own netip.Addr, add bool) string {
	rule := fmt.Sprintf(`-d %s/32 -m comment --comment paperboat-dev -j DNAT --to-destination %s`, public, own)
	script := "command -v iptables >/dev/null || exit 0\n" // without it there is nothing to remove
	if add {
		script = "command -v iptables >/dev/null || { echo iptables is missing; exit 1; }\n"
	}
	for _, chain := range []string{"OUTPUT", "PREROUTING"} { // this computer's own connections, its containers'
		if add {
			script += fmt.Sprintf("iptables -w 10 -t nat -I %s %s || exit 1\n", chain, rule)
		} else {
			script += fmt.Sprintf("while iptables -w 10 -t nat -C %[1]s %[2]s 2>/dev/null; do iptables -w 10 -t nat -D %[1]s %[2]s || exit 1; done\n", chain, rule)
		}
	}
	return script
}

func wayFile(dir string) string { return filepath.Join(dir, "public-address") }

// openWay adds the rules. What it is about to change is written down first, so that also the start after a killed run can undo it.
func (s *settings) openWay(ctx context.Context) error {
	if !s.behind.IsValid() {
		return nil
	}
	if err := os.WriteFile(wayFile(s.dir), []byte(s.address.String()+" "+s.behind.String()), 0o600); err != nil {
		return err
	}
	if err := asRoot(ctx, wayScript(s.address, s.behind, true)); err != nil {
		return fmt.Errorf("lead %s to %s on this computer: %w", s.address, s.behind, err)
	}
	return nil
}

// closeWay removes the rules a run in dir added.
func closeWay(ctx context.Context, dir string) error {
	raw, err := os.ReadFile(wayFile(dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	first, second, _ := strings.Cut(string(raw), " ")
	public, err := netip.ParseAddr(first)
	own, wrong := netip.ParseAddr(second)
	if err = errors.Join(err, wrong); err == nil {
		err = asRoot(ctx, wayScript(public, own, false))
	}
	if err != nil {
		return fmt.Errorf("remove the paperboat-dev rules of an earlier run from this computer (iptables -t nat -S), then delete %s: %w", wayFile(dir), err)
	}
	return os.Remove(wayFile(dir))
}

// asRoot runs script on this computer as root: directly, or through Docker, whose users have that right already.
func asRoot(ctx context.Context, script string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute) // the first time Docker may download the image
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", script)
	if os.Geteuid() != 0 {
		cmd = exec.CommandContext(ctx, "docker", "run", "--rm", "--privileged", "--pid", "host", "--network", "none", "--entrypoint", "nsenter", postgresImage,
			"--target", "1", "--mount", "--net", "sh", "-c", script)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
