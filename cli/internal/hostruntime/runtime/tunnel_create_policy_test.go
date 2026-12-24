//go:build darwin || linux || windows

package runtime

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
)

func TestStaticPolicyBindsATunnelCreateToItsOperationAndSingleUse(t *testing.T) {
	resolver := staticPolicyResolver{issuer: "https://api.example.test", environmentID: "env_1", machineID: "machine_1"}
	policy, err := resolver.Policy(protocol.Frame{Type: "request", Capability: server.TunnelCreateCapability, OperationID: "operation_1"})
	if err != nil || policy.CredentialClass != "tunnel_create" || len(policy.Scopes) != 1 || policy.Scopes[0] != "tunnel:create" || policy.OperationID != "operation_1" || !policy.SingleUse || policy.MachineID != "machine_1" {
		t.Fatalf("policy = %+v err=%v", policy, err)
	}
	on := &machineCapabilityController{desired: machineCapabilitySelection{TunnelManage: true}}
	if !on.Enabled(server.TunnelCreateCapability) || (&machineCapabilityController{}).Enabled(server.TunnelCreateCapability) {
		t.Error("tunnel creation does not follow tunnel_manage")
	}
}
