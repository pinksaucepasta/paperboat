//go:build darwin || linux

package hostinstall

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

// The local daemon and config sync units run as the recorded operator, exactly as hostd does.
func TestOperatorServicesRunAsTheRecordedOperator(t *testing.T) {
	root := t.TempDir()
	worker := filepath.Join(root, "pb")
	if err := os.WriteFile(worker, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	owner := Request{Platform: runtime.GOOS, User: "alice", Group: "alice", UID: 1234, GID: 1234, Home: "/home/alice", StateRoot: "/home/alice/.local/state/paperboat", ControlURL: "https://control.example.test"}
	definitions, err := operatorServiceDefinitions(owner, installPaths{worker: worker}, root)
	if err != nil {
		t.Fatal(err)
	}
	if len(definitions) != 2 || definitions[0].Kind != service.DaemonKind || definitions[1].Kind != service.ConfigKind {
		t.Fatalf("definitions = %+v", definitions)
	}
	for _, definition := range definitions {
		installer, err := service.New(definition)
		if err != nil {
			t.Fatal(err)
		}
		rendered, err := installer.Render()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(rendered), "/home/alice/.local/state/paperboat") {
			t.Fatalf("%s unit lacks the recorded state root:\n%s", definition.Kind, rendered)
		}
		want := "User=alice"
		if runtime.GOOS == "darwin" {
			want = "<string>alice</string>"
		}
		if !strings.Contains(string(rendered), want) || strings.Contains(string(rendered), "User=root") {
			t.Fatalf("%s unit does not run as the operator:\n%s", definition.Kind, rendered)
		}
	}
	// A root-only host (a server administered as root) has root as its operator.
	owner.User, owner.UID = "root", 0
	if _, err := operatorServiceDefinitions(owner, installPaths{worker: worker}, root); err != nil {
		t.Fatalf("a root operator was refused: %v", err)
	}
	for _, mismatch := range []Request{{User: "alice", UID: 0}, {User: "root", UID: 1234}} {
		owner.User, owner.UID = mismatch.User, mismatch.UID
		if _, err := operatorServiceDefinitions(owner, installPaths{worker: worker}, root); err == nil {
			t.Fatalf("account %s with uid %d was accepted", mismatch.User, mismatch.UID)
		}
	}
}

// The privileged step serves only the recorded operator: a sudo caller naming another uid is refused before any
// unit is written; root running the step directly (-1) and the operator itself are served.
func TestInstallOperatorServicesRefusesAnotherInvokingUID(t *testing.T) {
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	group, err := user.LookupGroupId(account.Gid)
	if err != nil {
		t.Fatal(err)
	}
	uid, _ := strconv.Atoi(account.Uid)
	gid, _ := strconv.Atoi(account.Gid)
	if uid == 0 {
		t.Skip("needs a non-root test account")
	}
	recorded := Request{Schema: SchemaV1, Platform: runtime.GOOS, User: account.Username, UID: uid, Group: group.Name, GID: gid, Home: account.HomeDir, StateRoot: filepath.Join(t.TempDir(), "state"), InstallationGeneration: 1}
	body, err := json.Marshal(recorded)
	if err != nil {
		t.Fatal(err)
	}
	originalLoad, originalRecorded := loadOperator, loadRecordedOperator
	t.Cleanup(func() { loadOperator, loadRecordedOperator = originalLoad, originalRecorded })
	loadOperator = func(invoking int) (Request, error) { return decodeInstallRequest(body, invoking) }
	loadRecordedOperator = func() (Request, error) { return decodeInstallRequest(body, uid) }
	if err := InstallOperatorServices(context.Background(), uid+1); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("another invoking uid: err = %v", err)
	}
	for _, invoking := range []int{-1, uid} {
		owner, err := operatorOwner(invoking)
		if err != nil || owner.User != account.Username {
			t.Fatalf("invoking uid %d: owner = %v, err = %v", invoking, owner, err)
		}
	}
}

// quietRunner stands in for systemctl and launchctl: launchd waits to see the job it bootstrapped running, and gone
// once booted out.
type quietRunner struct{ registered bool }

func (r *quietRunner) Run(_ context.Context, tool string, arguments ...string) error {
	if tool != "launchctl" || len(arguments) == 0 {
		return nil
	}
	switch arguments[0] {
	case "bootstrap":
		r.registered = true
	case "bootout":
		r.registered = false
	case "print", "kickstart":
		if !r.registered {
			return errors.New("launchctl: service not found")
		}
	}
	return nil
}

func (r *quietRunner) Output(ctx context.Context, tool string, arguments ...string) (string, error) {
	if err := r.Run(ctx, tool, arguments...); err != nil {
		return "", err
	}
	return "job = {\nstate = running\npid = 123\n}", nil
}

// A first `pb install` has no installation record until its commit, and an unpaired computer has no state root:
// the daemon unit is written from the request all the same, and rolling that install back removes it.
func TestFirstSuppliedInstallWritesTheDaemonUnitWithoutARecord(t *testing.T) {
	root := t.TempDir()
	worker := filepath.Join(root, "pb")
	if err := os.WriteFile(worker, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	originalLoad, originalRecorded, originalRunner := loadOperator, loadRecordedOperator, operatorServiceRunner
	t.Cleanup(func() {
		loadOperator, loadRecordedOperator, operatorServiceRunner = originalLoad, originalRecorded, originalRunner
	})
	operatorServiceRunner = &quietRunner{}
	missing := func() (Request, error) {
		_, err := os.Lstat(filepath.Join(root, "install-metadata.json"))
		return Request{}, err
	}
	loadRecordedOperator = missing
	loadOperator = func(int) (Request, error) { return missing() }
	group, err := user.LookupGroupId(strconv.Itoa(os.Getgid()))
	if err != nil {
		t.Fatal(err)
	}
	input := Request{Schema: SchemaV1, Platform: runtime.GOOS, User: "alice", Group: group.Name, UID: 1234, GID: 1234, Home: root, EnrollmentPending: true}
	paths := installPaths{worker: worker}
	if err := installSuppliedOperatorServices(context.Background(), input, "install-supplied", 1234, paths, root); err != nil {
		t.Fatal(err)
	}
	definitions, err := operatorServiceDefinitions(input, paths, root)
	if err != nil {
		t.Fatal(err)
	}
	installer, err := service.New(definitions[0])
	if err != nil {
		t.Fatal(err)
	}
	// Written by root, the declaration must be readable by the operator: a 0600 one failed every install's readiness.
	if info, err := os.Lstat(installer.DefinitionPath()); err != nil || os.Geteuid() == 0 && info.Mode().Perm() != 0o640 {
		t.Fatalf("daemon unit mode: %v %v", info, err)
	}
	body, err := os.ReadFile(installer.DefinitionPath())
	if err != nil || strings.Contains(string(body), "PAPERBOAT_RUNTIME_STATE_ROOT") {
		t.Fatalf("daemon unit: %v\n%s", err, body)
	}
	if err := installSuppliedOperatorServices(context.Background(), input, "rollback-supplied", 1234, paths, root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(installer.DefinitionPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("daemon unit kept after rollback: %v", err)
	}
}
