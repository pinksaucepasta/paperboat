package mesh

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/filelock"
	"github.com/pinksaucepasta/paperboat/shared/derpquic"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/tailscale/wireguard-go/device"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=peer-process-routing
	"tailscale.com/disco"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=peer-process-routing
	"tailscale.com/tailcfg"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=peer-process-routing
	"tailscale.com/types/key"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=peer-process-routing
	"tailscale.com/util/mak"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=peer-process-routing
	"tailscale.com/wgengine/magicsock"
)

// During an update a machine's old and new worker serve one key. This engine has its WireGuard session with one of them, and names it
// on every packet it sends over a relay (shared/derpquic/dupset.go). The question before a dial goes to the newest one, and says
// which one this engine wants to keep; the newest answers whether that one still lives, which it knows from a lock the system lets go of
// when a process ends, however it ends. So this engine neither leaves a living process nor waits for a dead one, whatever the relays
// have seen.

// CarrierFactory makes a relay carrier that names the processes its packets are for.
type CarrierFactory func(key.NodePrivate, func() *tailcfg.DERPRegion, PeerProcesses) magicsock.DERPCarrier

// PeerProcesses is what a relay carrier has to know of processes: its own engine's, the one a packet is for, whether to pass on what
// one sent, and whom to tell that one is connected nowhere.
type PeerProcesses struct {
	Own    derpquic.Process
	Of     func(peer key.NodePublic, packet []byte) derpquic.Process
	Accept func(peer key.NodePublic, process derpquic.Process, packet []byte) bool
	Gone   func(peer key.NodePublic, process derpquic.Process)
}

// processOf is the process of peer that packet is for: the one that has its session with this engine; for a question the newest one,
// or all, as for a goodbye; for an answer the one that asked.
func (s *Server) processOf(peer key.NodePublic, packet []byte) derpquic.Process {
	if IsMeowPacket(packet) {
		if answer, ok := parseMeowed(packet); ok {
			return answer.to
		}
		if question, ok := parseMeowPing(packet); ok && (question.all || question.left) {
			return derpquic.AllProcesses
		}
		return derpquic.NewestProcess
	}
	s.peerReadyMu.Lock()
	defer s.peerReadyMu.Unlock()
	return s.peerStarts[peer]
}

// acceptFrom reports whether to read packet, which this process of peer sent over a relay. Discovery messages and WireGuard's question for
// a new session count only from the process that has its session with this engine. Both have one key, so the addresses the other one tells
// every peer it knows, when it starts or its network changes, would lead the direct path of an open stream to a process that cannot
// read it, and a late new session with it would take the place of the present one. A process that wants a session asks first (meowPing).
func (s *Server) acceptFrom(peer key.NodePublic, process derpquic.Process, packet []byte) bool {
	initiation := len(packet) >= device.MessageInitiationSize && binary.LittleEndian.Uint32(packet) == device.MessageInitiationType
	if !initiation && !disco.LooksLikeDiscoWrapper(packet) {
		return true
	}
	s.peerReadyMu.Lock()
	noted, heard := s.peerStarts[peer]
	disco, back := s.spokenFor[peer]
	if back = back && noted == process; back {
		delete(s.spokenFor, peer)
	}
	s.peerReadyMu.Unlock()
	if back && s.startBackground() {
		go s.heardAgain(peer, disco) // the relay's reader does not wait for the peer map
	}
	if !heard {
		return !s.hasFlow(peer) // it may be to another process
	}
	return noted == process
}

// heardAgain adds a peer back that another engine of it said goodbye for, as the engine that has its session here is heard: its network
// was gone for longer than leftSilence, and its open streams are here.
func (s *Server) heardAgain(peer key.NodePublic, disco key.DiscoPublic) {
	defer s.background.Done()
	s.lb.policyMu.Lock() // after peerLeft is done
	defer s.lb.policyMu.Unlock()
	s.lb.mu.Lock()
	left := s.lb.left[peer]
	s.lb.mu.Unlock()
	if left && s.lb.onMeow(peer, disco) {
		diagnosticlog.TryInfo("native underlay session", "stage", "peer_heard_again")
	}
}

// sayLeft tells every process of peer but the one that stays that this engine is not theirs any more (peerLeft).
func (s *Server) sayLeft(peer key.NodePublic, regionID tailcfg.DERPRegionID, stays [meowNonceLen]byte) {
	mc := s.lb.sys.MagicSock.Get()
	goodbye := meowPing{node: s.lb.pub, disco: mc.DiscoPublicKey(), start: s.startID, keep: stays, left: true}
	if _, err := mc.SendDERPPacketTo(peer, regionID, goodbye.encode()); err != nil { // opens the relay when it was closed after a minute unused
		diagnosticlog.TryInfo("native underlay session", "stage", "goodbye_not_sent")
	}
}

// How long a peer's streams must have been silent before a goodbye from another engine of it ends them, and how long that is waited for.
// A living one sends every 3 s (peerquic KeepAlivePeriod); a dead one's streams end by themselves after 2 minutes.
const (
	leftSilence = 4 * time.Second
	leftWait    = 2 * time.Minute
)

// peerLeft forgets a peer that said goodbye until it asks again: this process would go on pinging it for 45 s after its last packet, and a
// ping shows it an address to go back to. The engine that says so can be a new one after a crash, which knows only that its streams
// are elsewhere, or the peer is being updated itself and its older process still has a stream here: that one is heard.
func (s *Server) peerLeft(peer key.NodePublic, goodbye meowPing) {
	noted := func() (start [meowNonceLen]byte, heard bool) {
		s.peerReadyMu.Lock()
		defer s.peerReadyMu.Unlock()
		start, heard = s.peerStarts[peer]
		return start, heard
	}
	had, heard := noted()
	if goodbye.keep == s.startID || !heard || !s.startBackground() {
		return
	}
	defer s.background.Done()
	if had != goodbye.start {
		s.peerReadyMu.Lock()
		waiting := s.leaving[peer]
		mak.Set(&s.leaving, peer, true)
		s.peerReadyMu.Unlock()
		if waiting {
			return // one goodbye waits for all
		}
		defer func() {
			s.peerReadyMu.Lock()
			defer s.peerReadyMu.Unlock()
			delete(s.leaving, peer)
		}()
		for wait := time.After(leftWait); ; {
			if now, _ := noted(); now != had {
				return // it asked meanwhile
			}
			if s.silence(peer) >= leftSilence {
				break
			}
			select {
			case <-time.After(leftSilence / 8):
			case <-wait:
				return
			case <-s.closingContext().Done():
				return
			}
		}
	}
	diagnosticlog.TryInfo("native underlay session", "stage", "peer_left")
	s.forgetHeard(peer)
	s.lb.policyMu.Lock()
	defer s.lb.policyMu.Unlock()
	s.lb.mu.Lock()
	mak.Set(&s.lb.left, peer, true)
	client := s.lb.clients[peer]
	s.lb.mu.Unlock()
	s.peerReadyMu.Lock()
	if had == goodbye.start {
		delete(s.spokenFor, peer)
	} else if client != nil { // else it is forgotten already
		mak.Set(&s.spokenFor, peer, client.DiscoKey)
	}
	s.peerReadyMu.Unlock()
	s.invalidateAuthorizedPeerLocked(peer)
}

// kept is the process of peer a dial stays with while it lives: the one that has an open flow, or the one at the only addresses this
// engine knows, which would go on answering there. Zero moves to the newest one.
func (s *Server) kept(peer key.NodePublic) (start [meowNonceLen]byte) {
	s.lb.mu.Lock()
	only := len(s.lb.contacts[peer].Endpoints) > 0 && s.lb.peerProcesses[peer].held == nil
	s.lb.mu.Unlock()
	if !only && !s.connected(peer) {
		return start
	}
	s.peerReadyMu.Lock()
	defer s.peerReadyMu.Unlock()
	return s.peerStarts[peer]
}

// askAgainWait spaces the background questions to one peer.
const askAgainWait = time.Second

// processGone is told by a relay that the process this engine sends to is connected nowhere while another one of peer is. That one is
// asked whether it still lives: only its relay connection may be gone, or it is on its way to the next relay. If it is dead, open
// flows learn of it now instead of after a long silence. A dial asks by itself.
func (s *Server) processGone(peer key.NodePublic, process derpquic.Process) {
	if !s.connected(peer) {
		return
	}
	s.peerReadyMu.Lock()
	w := s.peerReady[peer]
	ask := s.peerStarts[peer] == process && (w == nil || w.claimed) // an unanswered question already asks
	s.peerReadyMu.Unlock()
	if ask {
		s.askAgain(peer)
	}
}

// askAgain asks peer's newest process in the background; once more after a question that is being asked already.
func (s *Server) askAgain(peer key.NodePublic) {
	s.peerReadyMu.Lock()
	_, asking := s.asking[peer]
	mak.Set(&s.asking, peer, asking)
	s.peerReadyMu.Unlock()
	if asking {
		return
	}
	done := func(ended bool) bool {
		s.peerReadyMu.Lock()
		defer s.peerReadyMu.Unlock()
		if s.asking[peer] && !ended {
			s.asking[peer] = false
			return false
		}
		delete(s.asking, peer)
		return true
	}
	if !s.startBackground() {
		done(true)
		return
	}
	go func() {
		defer s.background.Done()
		for again := true; again; {
			ctx, cancel := context.WithTimeout(s.closingContext(), backgroundMeow)
			_ = s.awaitMeow(ctx, peer, nil)
			select {
			case <-ctx.Done():
			case <-time.After(askAgainWait):
			}
			again = !done(s.closingContext().Err() != nil)
			cancel()
		}
	}()
}

// holdProcess takes the lock that says this engine lives, and removes those of ended ones. Without it a newer process would take this one
// for dead, so a failure is logged; it does not keep the machine from serving.
func (s *Server) holdProcess() {
	if s.ProcessDir == "" {
		return
	}
	if err := s.lockProcess(); err != nil {
		diagnosticlog.TryWarn("this pb cannot show a newer one that it is alive; an update may end open connections", "error", err)
	}
}

func (s *Server) lockProcess() error {
	if err := os.MkdirAll(s.ProcessDir, 0o700); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// One process at a time, so that nobody removes a file between its creation and its lock.
	unlock, err := filelock.Lock(ctx, filepath.Join(s.ProcessDir, "lock"))
	if err != nil {
		return err
	}
	defer unlock()
	entries, err := os.ReadDir(s.ProcessDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if path := filepath.Join(s.ProcessDir, entry.Name()); entry.Name() != "lock" && !lockHeld(path) {
			_ = os.Remove(path)
		}
	}
	path := s.processPath(s.startID)
	release, err := filelock.Lock(ctx, path)
	if err != nil {
		return err
	}
	s.releaseProcess = sync.OnceFunc(func() { _, _ = release(), os.Remove(path) })
	return nil
}

// leaveProcess says that this engine has ended.
func (s *Server) leaveProcess() {
	if s.releaseProcess != nil {
		s.releaseProcess()
	}
}

func (s *Server) processPath(start [meowNonceLen]byte) string {
	return filepath.Join(s.ProcessDir, hex.EncodeToString(start[:]))
}

// lives reports whether the engine with this start id, of another process of this machine, still runs.
func (s *Server) lives(start [meowNonceLen]byte) bool {
	if s.ProcessDir == "" || start == ([meowNonceLen]byte{}) {
		return false
	}
	path := s.processPath(start)
	if _, err := os.Stat(path); err != nil {
		return false
	}
	return lockHeld(path)
}

// alone reports whether no other process of this machine serves its key.
func (s *Server) alone() bool {
	if s.ProcessDir == "" {
		return true
	}
	entries, err := os.ReadDir(s.ProcessDir)
	return err == nil && !slices.ContainsFunc(entries, func(entry os.DirEntry) bool {
		path := filepath.Join(s.ProcessDir, entry.Name())
		return entry.Name() != "lock" && path != s.processPath(s.startID) && lockHeld(path)
	})
}

// lockHeld reports whether another holder has the lock on path.
func lockHeld(path string) bool {
	now, cancel := context.WithCancel(context.Background())
	cancel()
	release, err := filelock.Lock(now, path) // tries once
	if err == nil {
		_ = release()
	}
	return errors.Is(err, context.Canceled)
}
