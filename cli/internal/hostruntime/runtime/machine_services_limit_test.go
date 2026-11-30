package runtime

import (
	"bytes"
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
