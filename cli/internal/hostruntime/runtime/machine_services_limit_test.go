package runtime

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMachineServicesLimitRefusalPrintedOncePerEpisode(t *testing.T) {
	var out bytes.Buffer
	s := &runtimeObservationSender{machineServicesLimitOut: &out}
	refused := []byte(`{"data":{"machine_services_policy":{"generation":1},"auxiliary_rejections":[{"observation":"machine_services","code":"machine_service_limit_reached","message":"You can share services from up to 128 machines."}]}}`)
	accepted := []byte(`{"data":{"machine_services_policy":{"generation":1}}}`)
	s.applyMachineServicesPolicy(refused)
	s.applyMachineServicesPolicy(refused)
	s.applyMachineServicesPolicy(nil) // a failed exchange does not restart the episode
	s.applyMachineServicesPolicy(refused)
	if got := strings.Count(out.String(), "up to 128 machines"); got != 1 {
		t.Fatalf("printed %d times, want once: %q", got, out.String())
	}
	s.applyMachineServicesPolicy(accepted)
	s.applyMachineServicesPolicy(refused)
	if got := strings.Count(out.String(), "machine_service_limit_reached") + strings.Count(out.String(), "up to 128 machines"); got != 2 {
		t.Fatalf("a new episode prints again: %q", out.String())
	}
}

func TestMachineServicesLimitNoticeFileFollowsResponses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runtime", MachineServicesNoticeFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("stale from a previous run\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := &runtimeObservationSender{machineServicesLimitOut: io.Discard, machineServicesNoticePath: path}
	s.applyMachineServicesPolicy([]byte(`{"data":{"machine_services_policy":{"generation":1}}}`))
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("a response without the refusal must clear a stale notice: %v", err)
	}
	s.applyMachineServicesPolicy([]byte(`{"data":{"auxiliary_rejections":[{"observation":"machine_services","code":"machine_service_limit_reached","message":"You can share services from up to 128 machines."}]}}`))
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "Services from this machine aren't shared: you can share services from up to 128 machines.\n" {
		t.Fatalf("notice = %q, %v", data, err)
	}
	s.applyMachineServicesPolicy([]byte(`{"data":{}}`))
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("notice not cleared: %v", err)
	}
}
