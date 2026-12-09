package native

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
)

// The flow log names a target only from a binding that decodes (or the validated SSH login user), never raw header text.
func TestFlowTargetOnlyFromValidBindings(t *testing.T) {
	binding := nativeprivate.Binding{Schema: nativeprivate.SchemaV1, ResourceKind: "tunnel", ResourceID: "tun_1", ResourceGeneration: 1, RouteID: "route_1", RouteGeneration: 1, TargetGeneration: 1, OwnerEndpointID: "machine_1", Protocol: "tcp", TargetScheme: "tcp", TargetAddress: "127.0.0.1:5432", ExpiresAt: time.Now().Add(time.Hour).UTC()}
	tcp, _ := json.Marshal(binding)
	binding.Protocol, binding.TargetScheme = "http", "http"
	http, _ := json.Marshal(binding)
	for _, tc := range []struct {
		header streamauth.Header
		want   string
	}{
		{streamauth.Header{Consumer: "private_tcp", Target: string(tcp)}, "5432"},
		{streamauth.Header{Consumer: "private_http", Target: string(http)}, "route_1"},
		{streamauth.Header{Consumer: "private_tcp", Target: `{"route_id":"forged"}`}, ""},
		{streamauth.Header{Consumer: "ssh", LoginUser: "deploy"}, "deploy"},
		{streamauth.Header{Consumer: "inspector", Target: string(http)}, ""},
		{streamauth.Header{Consumer: "terminal"}, ""},
	} {
		if got := flowTarget(tc.header); got != tc.want {
			t.Errorf("flowTarget(%s) = %q, want %q", tc.header.Consumer, got, tc.want)
		}
	}
}
