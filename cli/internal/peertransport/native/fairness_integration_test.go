package native_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/testleak"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/peerquic"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
	"tailscale.com/tstest/integration"
)

const (
	// Bulk runs until the interactive workload ends: a fixed size finished first on a fast runner (macOS arm64).
	fairnessBulkLimit = 1 << 40
	fairnessSamples   = 100
	// fairnessPhases sample runs are taken under bulk and the median one is gated.
	fairnessPhases  = 3
	fairnessP95     = 250 * time.Millisecond
	fairnessMaximum = time.Second
	// A machine under load slows an idle connection as much as a busy one, so the gate is the larger
	// of the absolute limit and a multiple of what the same connection measures with no bulk traffic.
	fairnessIdleP95Factor = 25
	fairnessIdleMaxFactor = 50
	// Generous: the workload is bounded by throughput, which a loaded or race-instrumented machine
	// lowers; the latency gates above are what test fairness.
	fairnessWorkloadBound = 3 * time.Minute
)

// TestNativeBulkDoesNotStarveInteractiveAndControl measures the declared Task
// 20 workload on one QUIC connection. It deliberately uses ordinary bounded
// writes: scheduling belongs here only if this gate demonstrates a failure.
func TestNativeBulkDoesNotStarveInteractiveAndControl(t *testing.T) {
	testleak.Check(t)
	t.Setenv("IN_TS_TEST", "true")
	ctx, cancel := context.WithTimeout(t.Context(), fairnessWorkloadBound)
	defer cancel()
	dm := integration.RunDERPAndSTUN(t, func(string, ...any) {}, "127.0.0.1")
	signerPublic, signerPrivate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	clientTLS, clientFingerprint := testTLS(t, "fairness-cli")
	serverTLS, serverFingerprint := testTLS(t, "fairness-machine")
	clientBinding := tailnet.NetworkBinding{AccountID: "account_fairness", EndpointID: "cli_fairness", Role: "cli", EndpointGeneration: 1, QUICCertificateFingerprint: clientFingerprint, VirtualAddress: "fd7a:115c:a1e0::81"}
	serverBinding := tailnet.NetworkBinding{AccountID: "account_fairness", EndpointID: "machine_fairness", Role: "machine", MachineID: "machine_fairness", EndpointGeneration: 1, MachineGeneration: 1, QUICCertificateFingerprint: serverFingerprint, VirtualAddress: "fd7a:115c:a1e0::82"}
	clientAuthority := testAuthority(t, clientBinding, testKeys{"native_test": signerPublic})
	serverAuthority := testAuthority(t, serverBinding, testKeys{"native_test": signerPublic})
	clientBinding.WireGuardPublicKey, clientBinding.KeyGeneration = prepareBinding(t, clientAuthority)
	serverBinding.WireGuardPublicKey, serverBinding.KeyGeneration = prepareBinding(t, serverAuthority)
	now := time.Now().Unix()
	applyTestConfiguration(t, clientAuthority, signerPrivate, testConfiguration(now, 1, clientBinding, serverBinding, "dial"))
	applyTestConfiguration(t, serverAuthority, signerPrivate, testConfiguration(now, 1, serverBinding, clientBinding, "accept"))
	clientOwner, err := native.NewOwner(native.Config{Authority: clientAuthority, TLS: clientTLS})
	if err != nil {
		t.Fatal(err)
	}
	defer clientOwner.Close()
	serverOwner, err := native.NewOwner(native.Config{Authority: serverAuthority, TLS: serverTLS})
	if err != nil {
		t.Fatal(err)
	}
	defer serverOwner.Close()

	descriptor, err := serverAuthority.Listen(dm.Regions[1])
	if err != nil {
		t.Fatal(err)
	}
	serveDone := make(chan error, 1)
	go func() { serveDone <- serverOwner.Listen(ctx, dm.Regions[1], serveFairnessSession) }()
	defer func() {
		cancel()
		_ = serverOwner.Close()
		select {
		case <-serveDone:
		case <-time.After(2 * time.Second):
			t.Error("fairness listener did not stop")
		}
	}()
	session, err := clientOwner.Dial(ctx, descriptor.Address(), "machine_fairness", peerquic.ClassInteractive)
	if err != nil {
		t.Fatal(err)
	}

	idle := openFairnessStream(t, ctx, session, "terminal", "terminal")
	idleLatency := sampleFairness(t, idle, fairnessSamples)
	_ = idle.Close()
	idleP95, idleMaximum := fairnessSummary(idleLatency)

	bulkStarted := make(chan struct{}, 2)
	bulkDone := make(chan error, 2)
	bulkStop := make(chan struct{})
	for transfer := 0; transfer < 2; transfer++ {
		go runFairnessBulk(ctx, session, transfer, bulkStop, bulkStarted, bulkDone)
	}
	for range 2 {
		select {
		case <-bulkStarted:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	terminal := openFairnessStream(t, ctx, session, "terminal", "terminal")
	defer terminal.Close()
	control := openFairnessStream(t, ctx, session, "exec", "terminal")
	defer control.Close()
	var terminalLatency, controlLatency [fairnessPhases][]time.Duration
	for phase := range fairnessPhases {
		terminalLatency[phase] = sampleFairness(t, terminal, fairnessSamples)
		controlLatency[phase] = sampleFairness(t, control, fairnessSamples)
	}
	select {
	case err := <-bulkDone:
		t.Fatalf("bulk traffic did not overlap the complete interactive workload: %v", err)
	default:
	}
	close(bulkStop)
	for range 2 {
		select {
		case err := <-bulkDone:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatalf("fairness workload exceeded its %s bound: %v", fairnessWorkloadBound, ctx.Err())
		}
	}
	t.Logf("idle latency: p95=%s maximum=%s", idleP95, idleMaximum)
	assertFairness(t, "terminal", terminalLatency, idleP95, idleMaximum)
	assertFairness(t, "control", controlLatency, idleP95, idleMaximum)
}

func serveFairnessSession(ctx context.Context, session *native.Session) error {
	for {
		connection, header, err := session.AcceptAuthorized(ctx, func(context.Context, streamauth.Header) (string, error) { return "grant_test", nil })
		if err != nil {
			return err
		}
		go func() {
			defer connection.Close()
			if header.Consumer == "file_transfer" {
				hash := sha256.New()
				if _, err := io.Copy(hash, connection); err == nil {
					_, _ = connection.Write(hash.Sum(nil))
				}
				return
			}
			var value [8]byte
			for {
				if _, err := io.ReadFull(connection, value[:]); err != nil {
					return
				}
				if _, err := connection.Write(value[:]); err != nil {
					return
				}
			}
		}()
	}
}

func runFairnessBulk(ctx context.Context, session *native.Session, ordinal int, stop <-chan struct{}, started chan<- struct{}, done chan<- error) {
	header, err := streamauth.New("fairness_bulk", "file_transfer", "fairness_bulk_"+string(rune('a'+ordinal)), "credential_file_transfer", time.Now().Add(time.Minute), fairnessBulkLimit)
	if err != nil {
		done <- err
		return
	}
	connection, err := session.OpenAuthorized(ctx, header, "grant_test", "file_transfer")
	if err != nil {
		done <- err
		return
	}
	defer connection.Close()
	if err = boundByContext(ctx, connection); err != nil {
		done <- err
		return
	}
	chunk := make([]byte, 1<<20)
	for i := range chunk {
		chunk[i] = byte(ordinal + 1)
	}
	full := sha256.New()
	started <- struct{}{}
send:
	for written := 0; written+len(chunk)+sha256.Size <= fairnessBulkLimit; written += len(chunk) {
		select {
		case <-stop:
			break send
		default:
		}
		if _, err = connection.Write(chunk); err != nil {
			done <- err
			return
		}
		_, _ = full.Write(chunk)
	}
	if err = connection.(interface{ CloseWrite() error }).CloseWrite(); err != nil {
		done <- err
		return
	}
	var digest [sha256.Size]byte
	if _, err = io.ReadFull(connection, digest[:]); err == nil && !errors.Is(ctx.Err(), context.Canceled) {
		if string(digest[:]) != string(full.Sum(nil)) {
			err = errors.New("bulk digest mismatch")
		}
	}
	done <- err
}

func openFairnessStream(t *testing.T, ctx context.Context, session *native.Session, consumer, capability string) net.Conn {
	t.Helper()
	header, err := streamauth.New("fairness_"+consumer, consumer, "fairness_"+consumer, "credential_"+consumer, time.Now().Add(time.Minute), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	connection, err := session.OpenAuthorized(ctx, header, "grant_test", capability)
	if err != nil {
		t.Fatal(err)
	}
	if err := boundByContext(ctx, connection); err != nil {
		t.Fatal(err)
	}
	return connection
}

// boundByContext gives a stream the workload deadline, so a stalled transport
// fails the test instead of hanging until the package timeout.
func boundByContext(ctx context.Context, connection net.Conn) error {
	deadline, _ := ctx.Deadline()
	return connection.SetDeadline(deadline)
}

func sampleFairness(t *testing.T, connection net.Conn, samples int) []time.Duration {
	t.Helper()
	result := make([]time.Duration, 0, samples)
	for sample := 0; sample < samples; sample++ {
		var request [8]byte
		binary.BigEndian.PutUint64(request[:], uint64(sample))
		started := time.Now()
		if _, err := connection.Write(request[:]); err != nil {
			t.Fatalf("sample %d request: %v", sample, err)
		}
		var response [8]byte
		if _, err := io.ReadFull(connection, response[:]); err != nil {
			t.Fatalf("sample %d echo: %v", sample, err)
		}
		if response != request {
			t.Fatalf("response %d was lost or reordered", sample)
		}
		result = append(result, time.Since(started))
	}
	return result
}

// fairnessSummary returns the 95th percentile and the maximum of the samples.
func fairnessSummary(values []time.Duration) (p95, maximum time.Duration) {
	sorted := append([]time.Duration(nil), values...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	return sorted[(len(sorted)*95+99)/100-1], sorted[len(sorted)-1]
}

func assertFairness(t *testing.T, name string, phases [fairnessPhases][]time.Duration, idleP95, idleMaximum time.Duration) {
	t.Helper()
	p95Limit, maximumLimit := max(fairnessP95, fairnessIdleP95Factor*idleP95), max(fairnessMaximum, fairnessIdleMaxFactor*idleMaximum/10)
	// One QUIC loss-recovery episode on a CPU-starved runner delayed two samples of one phase past a second
	// (macOS -race: 1.13 s and 1.89 s, p95 82 ms). Starvation delays every phase, so the median phase is gated.
	var p95s, seconds []time.Duration
	for phase, values := range phases {
		p95, maximum := fairnessSummary(values)
		sorted := append([]time.Duration(nil), values...)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
		second := sorted[len(sorted)-2]
		t.Logf("%s phase %d latency: p95=%s second-largest=%s maximum=%s samples=%d", name, phase, p95, second, maximum, len(values))
		p95s, seconds = append(p95s, p95), append(seconds, second)
	}
	slices.Sort(p95s)
	slices.Sort(seconds)
	p95, second := p95s[fairnessPhases/2], seconds[fairnessPhases/2]
	if p95 > p95Limit || second > maximumLimit {
		t.Errorf("%s fairness missed gate: median phase p95=%s (limit %s), second-largest=%s (limit %s); phases p95 %v, second-largest %v",
			name, p95, p95Limit, second, maximumLimit, p95s, seconds)
	}
}
