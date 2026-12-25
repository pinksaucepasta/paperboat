package runtime

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
)

// A route the server answers as removed, or leaves out of a full set, is logged with that reason
// (a temporary tunnel went 404 right after it was ready with no trace of why, 2026-11-21).
func TestRuntimeAdmissionRemovalsAreLoggedWithReason(t *testing.T) {
	var out bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	admission := func(route string) runtimewire.Admission {
		a := runtimewire.Admission{}
		a.Binding.RouteID, a.Binding.TunnelID = route, route
		return a
	}
	current := []runtimewire.Admission{admission("tunnel_a"), admission("tunnel_b")}
	delta := control.AdmissionUpdate{Removed: []string{"tunnel_a"}}
	next := mergeAdmissions(current, delta)
	logAdmissionRemovals(current, next, delta)
	full := control.AdmissionUpdate{Complete: true, Admissions: []runtimewire.Admission{admission("tunnel_a")}}
	next = mergeAdmissions(current, full)
	logAdmissionRemovals(current, next, full)
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 ||
		!strings.Contains(lines[0], "msg=runtime_admission_removed route_id=tunnel_a endpoint_id=tunnel_a reason=server_removed") ||
		!strings.Contains(lines[1], "msg=runtime_admission_removed route_id=tunnel_b endpoint_id=tunnel_b reason=absent_from_full_set") {
		t.Fatalf("removal log = %q", out.String())
	}
	// A mass removal logs ten routes with ids and one summary.
	out.Reset()
	many := make([]runtimewire.Admission, 25)
	for i := range many {
		many[i] = admission(fmt.Sprintf("tunnel_%02d", i))
	}
	logAdmissionRemovals(many, nil, control.AdmissionUpdate{Complete: true})
	lines = strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != removalLogDetail+1 || !strings.Contains(lines[removalLogDetail], "removed_count=25 reasons=map[absent_from_full_set:25]") {
		t.Fatalf("mass removal log = %q", out.String())
	}
	if detachReason(true) != "admission_changed" || detachReason(false) != "not_expected" {
		t.Fatal("detach reasons")
	}
}
