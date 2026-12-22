package udplink

import (
	"context"
	"errors"
	"net/netip"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/udpflow"
)

type fakePackets struct {
	mu      sync.Mutex
	sent    []string
	done    chan struct{}
	once    sync.Once
	answers chan packet
}

func (f *fakePackets) Send(client netip.AddrPort, payload []byte) {
	f.mu.Lock()
	f.sent = append(f.sent, string(payload))
	f.mu.Unlock()
	f.answers <- packet{client, append([]byte("re:"), payload...)} // a real channel answers later, never inside Send
}
func (f *fakePackets) Done() <-chan struct{} { return f.done }
func (f *fakePackets) Close() error          { f.once.Do(func() { close(f.done) }); return nil }

type fixture struct {
	opened  []*fakePackets
	refuse  error
	wait    time.Duration
	answers []string
	failed  int
	mu      sync.Mutex
}

func (f *fixture) open(ctx context.Context, handler udpflow.Handler) (Packets, error) {
	time.Sleep(f.wait)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refuse != nil {
		return nil, f.refuse
	}
	p := &fakePackets{done: make(chan struct{}), answers: make(chan packet, 16)}
	go func() {
		for {
			select {
			case a := <-p.answers:
				handler(a.client, a.payload)
			case <-p.done:
				return
			}
		}
	}()
	f.opened = append(f.opened, p)
	return p, nil
}

func (f *fixture) link(ctx context.Context) *Link {
	return New(ctx, f.open, func(_ netip.AddrPort, payload []byte) { f.answers = append(f.answers, string(payload)) }, func(error) { f.failed++ })
}

var local = netip.MustParseAddrPort("127.0.0.1:4000")

// The first packets wait for the channel and arrive in order; silence closes it and the next packet opens another.
func TestLinkOpensOnUseAndClosesAfterSilence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fixture{wait: time.Second}
		l := f.link(t.Context())
		l.Send(local, []byte("a"))
		l.Send(local, []byte("b"))
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if len(f.opened) != 1 || len(f.answers) != 2 || f.answers[0] != "re:a" || f.answers[1] != "re:b" {
			t.Fatalf("opened %d channels, answers %q", len(f.opened), f.answers)
		}
		time.Sleep(idleAfter + time.Second)
		synctest.Wait()
		if !ended(f.opened[0]) {
			t.Fatal("the channel outlived its silence")
		}
		l.Send(local, []byte("c"))
		time.Sleep(2 * time.Second)
		if len(f.opened) != 2 || f.opened[1].sent[0] != "c" {
			t.Fatalf("no new channel for a new packet: %d", len(f.opened))
		}
		l.Close()
		synctest.Wait()
		if !ended(f.opened[1]) {
			t.Fatal("the channel outlived its link")
		}
		l.Send(local, []byte("d"))
		synctest.Wait()
		if len(f.opened) != 2 {
			t.Fatal("a closed link opened a channel")
		}
	})
}

// A channel the machine or the network ended is replaced on the next packet.
func TestLinkReplacesAnEndedChannel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fixture{}
		l := f.link(t.Context())
		defer l.Close()
		l.Send(local, []byte("a"))
		synctest.Wait()
		_ = f.opened[0].Close()
		l.Send(local, []byte("lost"))
		synctest.Wait()
		if len(f.opened) != 1 {
			t.Fatal("a channel that ended at once was reopened at once")
		}
		time.Sleep(retryAfter)
		l.Send(local, []byte("b"))
		synctest.Wait()
		if len(f.opened) != 2 || len(f.answers) != 2 || f.answers[1] != "re:b" {
			t.Fatalf("%d channels, answers %q", len(f.opened), f.answers)
		}
	})
}

// A refusal is reported once and asked again only every few seconds, whatever the clients send.
func TestLinkRefusalIsNotHammered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fixture{refuse: errors.New("no access")}
		tries := 0
		l := New(t.Context(), func(ctx context.Context, h udpflow.Handler) (Packets, error) { tries++; return f.open(ctx, h) }, nil, func(error) { f.failed++ })
		defer l.Close()
		for range 1000 {
			l.Send(local, []byte("x"))
			time.Sleep(20 * time.Millisecond)
		}
		synctest.Wait()
		if tries > 5 || f.failed != 1 {
			t.Fatalf("%d tries in 20 s, %d reports", tries, f.failed)
		}
		// Once access is there the link works again.
		f.mu.Lock()
		f.refuse = nil
		f.mu.Unlock()
		time.Sleep(retryAfter)
		l.handler = func(netip.AddrPort, []byte) {}
		l.Send(local, []byte("back"))
		synctest.Wait()
		if len(f.opened) != 1 || f.opened[0].sent[0] != "back" {
			t.Fatal("the link did not recover")
		}
	})
}
