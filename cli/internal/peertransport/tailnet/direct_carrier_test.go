package tailnet

import "testing"

func TestAdmittedCarrierPinsWireGuardStateUntilClosedAndDiesWithItsSignedGrant(t *testing.T) {
	a, configuration, signer, _ := networkTestAuthority(t)
	if err := a.Apply(t.Context(), networkToken(t, signer, configuration)); err != nil {
		t.Fatal(err)
	}
	release, backing, err := a.TrackAdmittedCarrier("machine_test")
	if err != nil {
		t.Fatal(err)
	}
	if a.carrierPeers["machine_test"] != 1 || len(a.AdmittedScopes()) != 1 {
		t.Fatal("live WireGuard transport was not retained")
	}
	peer := configuration.Peers[0].Identity
	configuration.Generation++
	configuration.Peers = nil
	if err := a.Apply(t.Context(), networkToken(t, signer, configuration)); err != nil {
		t.Fatal(err)
	}
	if a.AllowsAdmittedCarrier("machine_test", peer, backing) {
		t.Fatal("transport survived signed withdrawal")
	}
	release()
	if a.carrierPeers["machine_test"] != 0 || len(a.AdmittedScopes()) != 0 {
		t.Fatal("closing the transport left WireGuard or admitted scope references")
	}
}

// A computer that was cut off from Paperboat while its access was taken away and given back held a connection opened on
// the old rights; the next configuration closed it under the ssh session just started on it (TestE2EUpdateAccess). Any
// saved team policy moves the generation the same way.
func TestAdmittedCarrierOutlivesPolicyChangesWhileAccessStands(t *testing.T) {
	a, configuration, signer, _ := networkTestAuthority(t)
	session := configuration.Peers[0].Scopes[0]
	standing := func(generation uint64, capability string) NetworkScope {
		return NetworkScope{ResourceKind: "machine_access", ResourceID: "machine_test", ResourceGeneration: generation, Capability: capability, Direction: "dial", Port: NetworkPort}
	}
	apply := func(scopes ...NetworkScope) {
		t.Helper()
		configuration.Generation++
		configuration.Peers[0].Scopes = scopes
		if err := a.Apply(t.Context(), networkToken(t, signer, configuration)); err != nil {
			t.Fatal(err)
		}
	}
	apply(session, standing(3, "exec"), standing(3, "managed_ssh"))
	release, backing, err := a.TrackAdmittedCarrier("machine_test")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	peer := configuration.Peers[0].Identity
	apply(standing(5, "managed_ssh")) // the session ended, the policy was saved twice and exec was taken away
	if !a.AllowsAdmittedCarrier("machine_test", peer, backing) {
		t.Fatal("a policy change closed the connection of a peer that still has access")
	}
	apply(session) // one session's right is not access to the machine
	if a.AllowsAdmittedCarrier("machine_test", peer, backing) {
		t.Fatal("the connection outlived the access to the machine")
	}
}
