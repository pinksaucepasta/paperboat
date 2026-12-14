package localwait

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

type watchBatch struct {
	snapshots []localapi.Snapshot
	err       error
}

type fakeClient struct {
	initial localapi.Snapshot
	batches []watchBatch
	watches int
}

func (f *fakeClient) Snapshot(context.Context) (localapi.Snapshot, error) { return f.initial, nil }

func (f *fakeClient) Watch(ctx context.Context, _ uint64) (<-chan localapi.Snapshot, <-chan error) {
	updates := make(chan localapi.Snapshot, 4)
	errorsOut := make(chan error, 1)
	if f.watches < len(f.batches) {
		batch := f.batches[f.watches]
		f.watches++
		for _, snapshot := range batch.snapshots {
			updates <- snapshot
		}
		close(updates)
		errorsOut <- batch.err
		close(errorsOut)
		return updates, errorsOut
	}
	go func() {
		defer close(updates)
		defer close(errorsOut)
		<-ctx.Done()
		errorsOut <- ctx.Err()
	}()
	return updates, errorsOut
}

func waitSnapshot(generation uint64, machine localapi.MachineStatus) localapi.Snapshot {
	return localapi.Snapshot{Schema: localapi.SnapshotSchemaV1, Generation: generation, ObservedAt: time.Date(2026, 8, 4, 12, 0, int(generation), 0, time.UTC), DaemonState: "ready", DaemonVersion: "dev", Machines: []localapi.MachineStatus{machine}}
}

func waitMachine() localapi.MachineStatus {
	return localapi.MachineStatus{ID: "machine_1", Alias: "Studio Mac", Eligible: true, RuntimeState: "offline", Generation: 4, SelectedPath: "none", TransferReadiness: "degraded", PreviewReadiness: "degraded", SSHReadiness: "unavailable", NATMappingIPv4: "unknown", NATMappingIPv6: "unknown", CaptivePortal: "unknown", PMTU: "unknown", RouterProtocol: "unknown", RouterMapping: "unknown", MappingLifetime: "unknown", UpdateHealth: "unknown"}
}

func TestWaitReadinessProgressionAndBoundMachineIdentity(t *testing.T) {
	machine := waitMachine()
	initial := waitSnapshot(1, machine)
	machine.RuntimeState = "ready"
	runtimeReady := waitSnapshot(2, machine)
	machine.SelectedPath = "relay"
	machine.RelayRegion = "bom"
	transportReady := waitSnapshot(3, machine)
	machine.SSHReadiness = "ready"
	sshReady := waitSnapshot(4, machine)

	for _, test := range []struct {
		condition string
		batches   []watchBatch
		wantGen   uint64
	}{
		{"runtime", []watchBatch{{snapshots: []localapi.Snapshot{runtimeReady}, err: io.EOF}}, 2},
		{"transport", []watchBatch{{snapshots: []localapi.Snapshot{runtimeReady}, err: io.EOF}, {snapshots: []localapi.Snapshot{transportReady}, err: io.EOF}}, 3},
		{"ssh", []watchBatch{{snapshots: []localapi.Snapshot{runtimeReady, transportReady, sshReady}, err: io.EOF}}, 4},
	} {
		client := &fakeClient{initial: initial, batches: test.batches}
		result, err := WaitTargetFromSnapshot(testDeadline(t), client, client.initial, machine.ID, test.condition)
		if err != nil || result.Schema != ResultSchemaV1 || result.Outcome != "ready" || result.Condition != test.condition || result.SnapshotGeneration != test.wantGen || result.Machine.ID != machine.ID {
			t.Fatalf("condition=%s result=%#v err=%v", test.condition, result, err)
		}
	}
}

func TestWaitReturnsTypedTerminalAndRemovalResults(t *testing.T) {
	machine := waitMachine()
	initial := waitSnapshot(1, machine)
	failed := machine
	failed.RuntimeState = "failed"
	failed.Health = []localapi.HealthItem{{Code: "machine_unavailable", Severity: "error", Title: "Machine is unavailable", Recovery: "Set up the machine again", ETag: "machine_unavailable"}}
	for _, test := range []struct {
		name string
		next localapi.Snapshot
		code string
	}{
		{"failed", waitSnapshot(2, failed), "machine_unavailable"},
		{"removed", localapi.Snapshot{Schema: localapi.SnapshotSchemaV1, Generation: 2, ObservedAt: initial.ObservedAt.Add(time.Second), DaemonState: "ready", DaemonVersion: "dev", Machines: []localapi.MachineStatus{}}, "machine_removed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := &fakeClient{initial: initial, batches: []watchBatch{{snapshots: []localapi.Snapshot{test.next}, err: io.EOF}}}
			result, err := WaitTargetFromSnapshot(testDeadline(t), client, client.initial, machine.ID, "runtime")
			if err != nil || result.Outcome != "failed" || result.Code != test.code || result.Machine.ID != machine.ID {
				t.Fatalf("result=%#v err=%v", result, err)
			}
		})
	}
}

func TestWaitReturnsTimeoutAndCancellationWithoutPolling(t *testing.T) {
	for _, test := range []struct {
		name    string
		context func() (context.Context, context.CancelFunc)
		outcome string
		code    string
	}{
		{"timeout", func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), 10*time.Millisecond)
		}, "timeout", "wait_timeout"},
		{"canceled", func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			cancel()
			return ctx, cancel
		}, "canceled", "wait_canceled"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := test.context()
			defer cancel()
			machine := waitMachine()
			client := &fakeClient{initial: waitSnapshot(1, machine)}
			result, err := WaitTargetFromSnapshot(ctx, client, client.initial, machine.ID, "transport")
			if err != nil || result.Outcome != test.outcome || result.Code != test.code || result.SnapshotGeneration != 1 {
				t.Fatalf("result=%#v err=%v", result, err)
			}
		})
	}
}

func TestResolveMachinePrefersExactIDAndRejectsAmbiguity(t *testing.T) {
	machines := []localapi.MachineStatus{{ID: "machine_1", Alias: "Studio"}, {ID: "Studio", Alias: "Other"}, {ID: "machine_2", Alias: "studio"}}
	selected, err := ResolveMachine(machines, "Studio")
	if err != nil || selected.ID != "Studio" {
		t.Fatalf("selected=%#v err=%v", selected, err)
	}
	if _, err := ResolveMachine(machines, "STUDIO"); !errors.Is(err, ErrMachineAmbiguous) {
		t.Fatal("ambiguous alias was accepted")
	}
	if _, err := ResolveMachine(machines, "missing"); !errors.Is(err, ErrMachineNotFound) {
		t.Fatal("missing machine was accepted")
	}
}

func TestWaitExpiredContextCannotClaimStaleReadiness(t *testing.T) {
	machine := waitMachine()
	machine.RuntimeState, machine.SelectedPath, machine.SSHReadiness = "ready", "direct", "ready"
	for _, condition := range []string{"runtime", "transport", "ssh"} {
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		client := &fakeClient{initial: waitSnapshot(1, machine)}
		result, err := WaitTargetFromSnapshot(ctx, client, client.initial, machine.ID, condition)
		cancel()
		if err != nil || result.Outcome != "timeout" || result.Code != "wait_timeout" || client.watches != 0 {
			t.Fatal("expired wait claimed cached readiness or created a watch")
		}
	}
}

func TestWaitMixedEOFFailureIsNotSilentlyRetried(t *testing.T) {
	machine := waitMachine()
	mixed := errors.Join(io.EOF, syscall.EIO)
	client := &fakeClient{initial: waitSnapshot(1, machine), batches: []watchBatch{{err: mixed}}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := WaitTargetFromSnapshot(ctx, client, client.initial, machine.ID, "transport")
	if !errors.Is(err, syscall.EIO) || !errors.Is(err, io.EOF) || client.watches != 1 {
		t.Fatal("independent watch failure was lost or retried as clean EOF")
	}
}

type cyclicWatchFailure struct{}

func (e *cyclicWatchFailure) Error() string { panic("private failure must not be formatted") }
func (e *cyclicWatchFailure) Unwrap() error { return e }

func TestWatchTerminationRequiresCompleteOwnedCleanup(t *testing.T) {
	for _, tc := range []struct {
		err, contextErr error
		want            bool
	}{
		{io.EOF, nil, true},
		{errors.Join(io.EOF, syscall.EIO), nil, false},
		{context.Canceled, context.Canceled, true},
		{errors.Join(context.Canceled, syscall.EIO), context.Canceled, false},
		{context.DeadlineExceeded, context.DeadlineExceeded, true},
		{context.DeadlineExceeded, context.Canceled, false},
		{&cyclicWatchFailure{}, context.Canceled, false},
		{(*cyclicWatchFailure)(nil), context.Canceled, false},
	} {
		if normalWatchTermination(tc.err, tc.contextErr) != tc.want {
			t.Fatalf("watch classification wrong for %T", tc.err)
		}
	}
}

func TestWaitRejectsInvalidInputAndPropagatesWatchFailure(t *testing.T) {
	if _, err := WaitTargetFromSnapshot(testDeadline(t), nil, waitSnapshot(1, waitMachine()), "machine_1", "runtime"); err == nil {
		t.Fatal("nil client was accepted")
	}
	machine := waitMachine()
	watchErr := errors.New("watch failed")
	client := &fakeClient{initial: waitSnapshot(1, machine), batches: []watchBatch{{err: watchErr}}}
	if _, err := WaitTargetFromSnapshot(testDeadline(t), client, client.initial, machine.ID, "runtime"); !errors.Is(err, watchErr) {
		t.Fatalf("watch err=%v", err)
	}
}

func TestWaitResultContractFixtures(t *testing.T) {
	file, err := os.Open("../../testdata/contracts/fixtures/cli/wait-results.ndjson")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	seen := map[string]bool{}
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var result Result
		decoder := json.NewDecoder(strings.NewReader(scanner.Text()))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&result); err != nil || result.Validate() != nil {
			t.Fatalf("invalid fixture %q: decode=%v validate=%v", scanner.Text(), err, result.Validate())
		}
		seen[result.Outcome] = true
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	for _, outcome := range []string{"ready", "timeout", "canceled", "failed"} {
		if !seen[outcome] {
			t.Fatalf("missing %s fixture", outcome)
		}
	}
}

func testDeadline(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestWaitRequiresADeadline(t *testing.T) {
	machine := waitMachine()
	client := &fakeClient{initial: waitSnapshot(1, machine)}
	if _, err := WaitTargetFromSnapshot(context.Background(), client, client.initial, machine.ID, "runtime"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an unbounded wait = %v, want ErrInvalid", err)
	}
	if _, err := WaitTargetFromSnapshot(context.Background(), client, client.initial, machine.ID, "runtime"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an unbounded target wait = %v, want ErrInvalid", err)
	}
}

// otherMachine is a machine of the account that is not the one waited for: the daemon lists it while it lacks the target.
func otherMachine() localapi.MachineStatus {
	other := waitMachine()
	other.ID, other.Alias = "machine_9", "Elsewhere"
	return other
}

// laterClient lists the machine only from its n-th snapshot on: a daemon that restarted and has not rebuilt its inventory.
type laterClient struct {
	fakeClient
	machine localapi.MachineStatus
	appears int
	calls   int
}

func (c *laterClient) Snapshot(context.Context) (localapi.Snapshot, error) {
	c.calls++
	if c.calls < c.appears {
		return waitSnapshot(uint64(c.calls), otherMachine()), nil
	}
	return waitSnapshot(uint64(10+c.calls), c.machine), nil
}

// F21-01 drill 2026-11-12: after a daemon restart `pb wait` answered "machine was not found" for a machine that exists. A name
// the daemon does not list yet is looked up again until the deadline, and only then is it "not found".
func TestWaitKeepsLookingForANameWhileTheDaemonRebuildsItsInventory(t *testing.T) {
	old := resolveRetryEvery
	resolveRetryEvery = time.Millisecond
	t.Cleanup(func() { resolveRetryEvery = old })
	machine := waitMachine()
	machine.RuntimeState = "ready"
	client := &laterClient{machine: machine, appears: 4}
	empty := waitSnapshot(1, otherMachine())
	result, err := WaitTargetFromSnapshot(testDeadline(t), client, empty, machine.Alias, "runtime")
	if err != nil || result.Outcome != "ready" || result.Machine.ID != machine.ID || client.calls < 4 {
		t.Fatalf("result=%#v err=%v snapshots asked=%d", result, err, client.calls)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	never := &laterClient{machine: machine, appears: 1 << 30}
	if _, err := WaitTargetFromSnapshot(ctx, never, empty, machine.Alias, "runtime"); !errors.Is(err, ErrMachineNotFound) || never.calls < 2 {
		t.Fatalf("a name that never appears must be 'not found' at the deadline: err=%v snapshots asked=%d", err, never.calls)
	}

	ambiguous := empty
	twin := machine
	twin.ID = "machine_2"
	ambiguous.Machines = []localapi.MachineStatus{machine, twin}
	if _, err := WaitTargetFromSnapshot(testDeadline(t), &laterClient{machine: machine, appears: 1}, ambiguous, machine.Alias, "runtime"); !errors.Is(err, ErrMachineAmbiguous) {
		t.Fatalf("an ambiguous name is refused at once: %v", err)
	}
}
