//go:build darwin || linux

package localdaemon

import (
	"archive/zip"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

type fixedSnapshot localapi.Snapshot

func (s fixedSnapshot) Snapshot(context.Context) (localapi.Snapshot, error) {
	return localapi.Snapshot(s), nil
}

// X-42 on the fleet: the bundle pb bugreport writes still named every machine, because the daemon marshalled its
// snapshot without bugreportStatus. This reads the status.json of a real bundle.
func TestBugreportBundleStatusNamesNoOtherMachine(t *testing.T) {
	service := diagnosticService{recorder: diagnostics.NewMemoryRecorder(), stateRoot: shorttemp.Dir(t), ownerUID: os.Getuid(), clock: time.Now,
		snapshots: fixedSnapshot{DaemonState: "ready", Machines: []localapi.MachineStatus{{ID: "machine_other", Alias: "studio-other", OwnerAccount: "acct_other", WorkspaceRoot: "/home/alice", SelectedPath: "direct"}}}}
	bundle, err := service.CreateBugreport(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	archive, err := zip.OpenReader(bundle.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	file, err := archive.Open("status.json")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(file)
	if err != nil {
		t.Fatal(err)
	}
	status := string(raw)
	for _, leaked := range []string{"machine_other", "studio-other", "acct_other", "/home/alice"} {
		if strings.Contains(status, leaked) {
			t.Errorf("the bundle's status.json holds %q: %s", leaked, status)
		}
	}
	if !strings.Contains(status, `"selected_path":"direct"`) {
		t.Errorf("the bundle lost the selected path (F21-06): %s", status)
	}
}

// The bundle holds each service's profiles, says which are missing, and carries the dropped-report counts.
func TestBugreportBundleHoldsProfilesAndDropCounts(t *testing.T) {
	service := diagnosticService{recorder: diagnostics.NewMemoryRecorder(), stateRoot: shorttemp.Dir(t), ownerUID: os.Getuid(), clock: time.Now,
		snapshots: fixedSnapshot{DaemonState: "ready"},
		peer: func(_ context.Context, process, item string) (procdiag.Answer, error) {
			if process == procdiag.ProcessWorker {
				return procdiag.Answer{}, errors.New("no worker")
			}
			if item == procdiag.ItemDrops {
				return procdiag.Answer{Drops: &procdiag.Drops{ErrorsRateLimited: 9}}, nil
			}
			return procdiag.Local(item)
		}}
	bundle, err := service.CreateBugreport(t.Context())
	if err != nil || bundle.Validate() != nil {
		t.Fatalf("bundle=%+v err=%v", bundle, err)
	}
	archive, err := zip.OpenReader(bundle.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	files := map[string][]byte{}
	for _, entry := range archive.File {
		file, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		files[entry.Name], err = io.ReadAll(file)
		if err != nil {
			t.Fatal(err)
		}
		file.Close()
	}
	for _, process := range []string{"daemon", "hostd"} {
		for _, name := range procdiag.Profiles {
			if _, ok := files["profiles/"+process+"-"+name+".txt"]; !ok {
				t.Errorf("no %s %s profile", process, name)
			}
		}
	}
	if !strings.Contains(string(files["profiles/daemon-goroutine.txt"]), "goroutine ") {
		t.Errorf("daemon goroutine dump is empty")
	}
	manifest := string(files["manifest.json"])
	for _, want := range []string{`"reporting_drops":{"daemon":{`, `"errors_rate_limited":9`, `{"process":"worker","name":"goroutine","bytes":0,"unavailable":true}`} {
		if !strings.Contains(manifest, want) {
			t.Errorf("manifest lacks %s: %s", want, manifest)
		}
	}
	if report, err := service.ReportingDrops(t.Context()); err != nil || report.Daemon == nil || report.Hostd == nil || report.Hostd.ErrorsRateLimited != 9 || report.Worker != nil {
		t.Errorf("report=%+v err=%v", report, err)
	}
}

// Health prose names peers by alias; a bug report numbers them, and the daemon's own snapshot keeps the names.
func TestBugreportStatusNumbersPeerAliasesInHealth(t *testing.T) {
	snapshot := localapi.Snapshot{Machines: []localapi.MachineStatus{{Alias: "studio"}, {Alias: "studio-mac", Health: []localapi.HealthItem{{Title: "No path to studio-mac", Recovery: "check studio studio-mac, then studio."}}}},
		Health: []localapi.HealthItem{{Title: "studio-mac is identical to studio's key", Recovery: "studios stay"}}}
	raw, err := bugreportStatus(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"No path to machine-2", "check machine-1 machine-2, then machine-1.", "machine-2 is identical to machine-1's key", "studios stay"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("status lacks %q: %s", want, raw)
		}
	}
	if snapshot.Health[0].Title != "studio-mac is identical to studio's key" || snapshot.Machines[1].Health[0].Title != "No path to studio-mac" {
		t.Error("the daemon's snapshot was changed")
	}
}
