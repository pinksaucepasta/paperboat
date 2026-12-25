package forward_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/forward"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
)

// flakySource is a server whose peer directory can go away.
type flakySource struct {
	*fakeSource
	down atomic.Bool
}

func (f *flakySource) Peers(ctx context.Context) (nodemesh.PeersResponse, error) {
	if f.down.Load() {
		return nodemesh.PeersResponse{}, errors.New("control plane unreachable")
	}
	return f.fakeSource.Peers(ctx)
}

// withFlakyPeers makes n read its peer directory through a source that can fail, and trust a stale one for stale.
func withFlakyPeers(n *node, stale time.Duration, extra func(*forward.Config)) *flakySource {
	f := &flakySource{fakeSource: n.src}
	n.cfg = func(c *forward.Config) {
		c.Peers = f
		c.MaxPeerStale = stale
		if extra != nil {
			extra(c)
		}
	}
	return f
}

func TestMeshPeerExpiryClosesLinks(t *testing.T) {
	tr := newTrio(t)
	a, b := tr.node(t, "a"), tr.node(t, "b") // a dials b
	flaky := withFlakyPeers(a, 400*time.Millisecond, nil)
	b.held.put(appName)
	cluster(a, b)
	eventually(t, "a links b and learns its name", func() bool { return a.mesh.Stats().Links == 1 && holdersOf(a, appName) == "b" })

	flaky.down.Store(true)
	if a.mesh.Stats().Links != 1 {
		t.Fatal("trust must outlive a short control-plane outage")
	}
	eventually(t, "link closed and names withdrawn after the outage outlasted MaxPeerStale", func() bool {
		return a.mesh.Stats().Links == 0 && holdersOf(a, appName) == ""
	})
	time.Sleep(600 * time.Millisecond)
	if a.mesh.Stats().Links != 0 {
		t.Fatal("a link came back while the peer directory was expired")
	}

	flaky.down.Store(false)
	eventually(t, "link and names restored by the next good refresh", func() bool { return a.mesh.Stats().Links == 1 && holdersOf(a, appName) == "b" })
}

func TestPeerCurrentFalseWhenExpired(t *testing.T) {
	tr := newTrio(t)
	a, b := tr.node(t, "a"), tr.node(t, "b") // b never starts: only a's directory matters
	var skew atomic.Int64
	flaky := withFlakyPeers(a, time.Second, func(c *forward.Config) {
		c.Now = func() time.Time { return time.Now().Add(time.Duration(skew.Load())) }
	})
	a.src.setPeers(b.peer())
	a.start()
	bp := b.peer()
	eventually(t, "b current", func() bool { return a.mesh.PeerCurrent(bp) })
	nobody := bp
	nobody.NodeID = "nobody"
	if a.mesh.PeerCurrent(nobody) {
		t.Fatal("a node outside the directory is not current")
	}

	flaky.down.Store(true)
	time.Sleep(300 * time.Millisecond) // several failed refreshes, still inside MaxPeerStale
	if !a.mesh.PeerCurrent(bp) {
		t.Fatal("the last good directory must stay trusted inside MaxPeerStale")
	}
	skew.Store(int64(2 * time.Second))
	eventually(t, "b no longer current once the directory expired", func() bool { return !a.mesh.PeerCurrent(bp) })

	flaky.down.Store(false)
	eventually(t, "b current again", func() bool { return a.mesh.PeerCurrent(bp) })
}

// shortLivedCertificate is a node carrier certificate that stops being valid after life.
func shortLivedCertificate(t *testing.T, life time.Duration) (tls.Certificate, string, time.Time) {
	t.Helper()
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	template := &x509.Certificate{SerialNumber: big.NewInt(4), Subject: pkix.Name{CommonName: "edge carrier"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(life), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nodemesh.SPKIPin(leaf), leaf.NotAfter // x509 times have 1 s resolution
}

func TestMeshLinkEndsAtCertExpiry(t *testing.T) {
	tr := newTrio(t)
	a, b := tr.node(t, "a"), tr.node(t, "b") // a dials b
	var notAfter time.Time
	b.link, b.pin, notAfter = shortLivedCertificate(t, 4*time.Second)
	cluster(a, b)
	eventually(t, "link up", func() bool { return a.mesh.Stats().Links == 1 && b.mesh.Stats().Links == 1 })
	if !time.Now().Before(notAfter) {
		t.Fatal("the certificate expired before the link came up; the test is too slow to prove anything")
	}
	eventually(t, "link ended", func() bool { return a.mesh.Stats().Links == 0 })
	if time.Now().Before(notAfter) {
		t.Fatalf("the link ended %v before its peer's certificate expired", time.Until(notAfter))
	}
}

// TestPeerCurrentRefusesChangedIdentity: a peer a link authenticated stays current only while the directory still lists
// it under the same pin, address and process epoch; any change (or an unlisted node) makes an Open from that link refused.
func TestPeerCurrentRefusesChangedIdentity(t *testing.T) {
	tr := newTrio(t)
	a, b, other := tr.node(t, "a"), tr.node(t, "b"), tr.node(t, "other")
	a.cfg = func(c *forward.Config) { c.PeerInterval = time.Hour } // the quiet changes below must not be refreshed away
	bp := b.peer()
	bp.ProcessEpoch = "epoch-1"
	a.src.setPeers(bp)
	a.start()
	eventually(t, "b current", func() bool { return a.mesh.PeerCurrent(bp) })

	listed := func(mutate func(*nodemesh.Peer)) bool {
		cur := bp
		mutate(&cur)
		a.mesh.SetPeersQuietly([]nodemesh.Peer{cur})
		return a.mesh.PeerCurrent(bp)
	}
	for name, mutate := range map[string]func(*nodemesh.Peer){
		"pin rotated":   func(p *nodemesh.Peer) { p.SPKISHA256 = other.pin },
		"epoch changed": func(p *nodemesh.Peer) { p.ProcessEpoch = "epoch-2" },
		"host changed":  func(p *nodemesh.Peer) { p.Host = "192.0.2.1" },
		"port changed":  func(p *nodemesh.Peer) { p.Port++ },
	} {
		if listed(mutate) {
			t.Fatalf("%s: the old link's peer must not be current", name)
		}
	}
	if !listed(func(*nodemesh.Peer) {}) {
		t.Fatal("an unchanged directory entry must stay current")
	}
}

// replacement starts a node's next process for an edge swap: same node id, pin and peer directory, its own listener
// and holdings (in production the listener's socket moves; here the old one simply stops being visited).
func (c trio) replacement(t *testing.T, old *node) *node {
	n := c.node(t, old.id)
	n.link, n.pin, n.src = old.link, old.pin, old.src
	n.start()
	return n
}

// TestMeshSwapZeroFailedForwards swaps one node's process twice back to back in a three-node mesh, the lowest and
// the highest node id: the new process links to every peer while the old one serves, the temporary tunnel it holds moves from
// the old to the new process, the old one releases and exits. Visitors through the swapping node to a peer's route,
// and through the peers to the moving temporary tunnel, never fail; a stream forwarded to the old process survives the swap.
func TestMeshSwapZeroFailedForwards(t *testing.T) {
	for _, swapID := range []string{"edge-a", "edge-c"} {
		t.Run(swapID, func(t *testing.T) {
			c := newTrio(t)
			nodes := map[string]*node{}
			for _, id := range []string{"edge-a", "edge-b", "edge-c"} {
				nodes[id] = c.node(t, id)
				nodes[id].src.setSeed(appName, "edge-b")
				nodes[id].src.setSeed("app2.example.test", swapID)
			}
			peers := []*node{}
			for id, n := range nodes {
				if id != swapID {
					peers = append(peers, n)
				}
			}
			nodes["edge-b"].held.put(appName)
			nodes[swapID].held.put("app2.example.test")
			cluster(nodes["edge-a"], nodes["edge-b"], nodes["edge-c"])
			eventually(t, "every link and map", func() bool {
				for _, n := range nodes {
					if n.mesh.Stats().Links != 2 {
						return false
					}
				}
				return holdersOf(peers[0], "app2.example.test") == swapID && holdersOf(nodes[swapID], appName) == "edge-b"
			})
			inflight, err := upgrade(t, peers[0], "app2.example.test", c.holder.pool) // to the first process
			if err != nil {
				t.Fatal(err)
			}
			defer inflight.Close()

			var serving atomic.Pointer[node]
			serving.Store(nodes[swapID])
			var failures atomic.Int64
			var visits sync.WaitGroup
			done := make(chan struct{})
			// The visitors report through t, so none may outlive the subtest: a t.Fatal below (the replacement not
			// linking, a forward sent to the draining process) returns early, and a visitor failing against the
			// meshes that t.Cleanup then stops would panic with "Fail in goroutine after ... has completed".
			stopVisits := sync.OnceFunc(func() {
				close(done)
				visits.Wait()
			})
			defer stopVisits()
			loop := func(via func() *node, name string) {
				visits.Go(func() {
					for {
						select {
						case <-done:
							return
						default:
						}
						n := via()
						if status, _, _, err := visit(t, n, name, c.holder.pool); err != nil || status != 200 {
							failures.Add(1)
							t.Errorf("visit %s via %s: %d %v", name, n.id, status, err)
						}
						time.Sleep(100 * time.Millisecond) // under the listener's per-address handshake rate

					}
				})
			}
			loop(serving.Load, appName)
			for _, p := range peers {
				loop(func() *node { return p }, "app2.example.test")
			}

			first := true
			for range 2 { // back to back, well under 5 s apart
				old := serving.Load()
				next := c.replacement(t, old)
				select {
				case <-next.mesh.Linked():
				case <-time.After(10 * time.Second):
					t.Fatal("the replacement never finished linking")
				}
				if next.mesh.Stats().Links != 2 {
					t.Fatalf("the replacement linked to %d of 2 peers", next.mesh.Stats().Links)
				}
				serving.Store(next) // the listener moves to the new process
				old.mesh.Release()
				next.held.put("app2.example.test") // the temporary tunnel's carrier moves: attaches to the new process
				eventually(t, "the peers to see the new process hold the tunnel and the old one draining", func() bool {
					for _, p := range peers {
						if h := p.mesh.Directory().Holders("app2.example.test"); len(h) != 2 || !h[1].Draining {
							return false
						}
					}
					return true
				})
				accepted := old.mesh.Stats().Accepted
				time.Sleep(200 * time.Millisecond)
				if got := old.mesh.Stats().Accepted; got != accepted {
					t.Fatalf("peers sent %d new forwards to the draining process", got-accepted)
				}
				old.held.drop("app2.example.test") // the temporary tunnel leaves the old process
				time.Sleep(300 * time.Millisecond)
				if first {
					if err := echoOnce(inflight, "still here after the release"); err != nil {
						t.Fatalf("the swap cut a stream forwarded to the old process: %v", err)
					}
					first = false
				}
				stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				err := old.mesh.Stop(stop) // the old process exits
				cancel()
				if err != nil {
					t.Fatal(err)
				}
				time.Sleep(200 * time.Millisecond)
			}
			stopVisits()
			if failures.Load() != 0 || serving.Load().mesh.Stats().Accepted == 0 {
				t.Fatalf("failures %d, last process %+v", failures.Load(), serving.Load().mesh.Stats())
			}
		})
	}
}
