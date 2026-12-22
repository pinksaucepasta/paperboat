package mint

import (
	"testing"
	"time"
)

func TestValidNativeTarget(t *testing.T) {
	for _, c := range []struct {
		kind, address string
		want          bool
	}{
		{"machine_service", "127.0.0.1:22", true},
		{"machine_service", "[::1]:22", true},
		{"machine_service", "192.168.1.10:22", false}, // existing kinds stay loopback-only
		{"machine_lan_service", "192.168.1.10:445", true},
		{"machine_lan_service", "[fd12:3456::10]:22", true},
		{"machine_lan_service", "nas.home.example:445", true},
		{"machine_lan_service", "10.0.0.1:22", true},
		{"machine_lan_service", "127.0.0.1:22", false},
		{"machine_lan_service", "127.100.128.1:22", false},
		{"machine_lan_service", "[::1]:22", false},
		{"machine_lan_service", "[::ffff:127.0.0.1]:22", false},
		{"machine_lan_service", "169.254.169.254:80", false},
		{"machine_lan_service", "169.254.1.1:80", false},
		{"machine_lan_service", "[fe80::1]:22", false},
		{"machine_lan_service", "[fe80::1%eth0]:22", false},
		{"machine_lan_service", "[fd00:ec2::254]:80", false},
		{"machine_lan_service", "100.100.100.200:80", false},
		{"machine_lan_service", "0.0.0.0:22", false},
		{"machine_lan_service", "0.1.2.3:22", false},
		{"machine_lan_service", "[::]:22", false},
		{"machine_lan_service", "224.0.0.251:5353", false},
		{"machine_lan_service", "[ff02::1]:22", false},
		{"machine_lan_service", "255.255.255.255:9", false},
		{"machine_lan_service", "[64:ff9b::a9fe:a9fe]:80", false},
		{"machine_lan_service", "[2002:a9fe:a9fe::1]:80", false},
		{"machine_lan_service", "[::7f00:1]:22", false},
		{"machine_lan_service", "localhost:22", false},
		{"machine_lan_service", "printer.local:631", false},
		{"machine_lan_service", "router.lan:80", false},
		{"machine_lan_service", "nas:445", false},
		{"machine_lan_service", "NAS.home.example:445", false},
		{"machine_lan_service", "1.2.3:445", false},
		{"machine_lan_service", "192.168.1.10:0", false},
		{"machine_lan_service", "192.168.1.10:022", false},
		{"machine_lan_service", "192.168.1.10", false},
		{"machine_exit", "example.test:443", true},
		{"machine_exit", "93.184.216.34:443", true},
		{"machine_exit", "10.0.0.1:443", false},
		{"machine_exit", "192.168.1.1:80", false},
		{"machine_exit", "172.16.0.1:80", false},
		{"machine_exit", "100.64.0.1:80", false},
		{"machine_exit", "[fd12::1]:80", false},
		{"machine_exit", "169.254.169.254:80", false},
		{"tunnel", "192.168.1.10:445", false},
	} {
		if got := ValidNativeTarget(c.kind, c.address); got != c.want {
			t.Errorf("%s %s: %v, want %v", c.kind, c.address, got, c.want)
		}
	}
}

// LAN service and exit credentials sign and verify with the machine fences; their targets are never loopback, and the
// machine service kind keeps its loopback-only target.
func TestLANAndExitCredentialsBindFencesAndTargets(t *testing.T) {
	provider, err := NewEphemeral(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	base := CredentialInput{Issuer: "https://api.example.test", Audience: "paperboat-machine", Subject: "caller", JTI: "native-lan-test", IssuedAt: now, ExpiresAt: now.Add(time.Minute), CredentialClass: "native_private", WorkspaceID: "personal", ActorAccountID: "caller", Scopes: []string{"private:native"}, EnvironmentID: "environment", AccountID: "caller", UserID: "caller", MachineID: "machine", CLIClientSessionID: "cli", AssignmentID: "access", OperationID: "lan-service-test", ResourceKind: "machine_lan_service", ResourceID: "machine", RouteID: "tcp:445", Protocol: "tcp", TargetScheme: "tcp", TargetAddress: "192.168.1.10:445", ExpectedGeneration: 1, RouteGeneration: 1, TargetGeneration: 3, InstallationGeneration: 1, BootID: "boot-012345678901", PolicyGeneration: 1, AnnouncementGeneration: 3}
	exit := base
	exit.JTI, exit.ResourceKind, exit.RouteID, exit.TargetAddress = "native-exit-test", "machine_exit", "tcp:443", "example.test:443"
	for _, input := range []CredentialInput{base, exit} {
		token, err := provider.SignCredential(input)
		if err != nil {
			t.Fatalf("%s: %v", input.ResourceKind, err)
		}
		claims, err := provider.VerifyCredential(token, input.Issuer, "native_private", now)
		if err != nil || claims.ResourceKind != input.ResourceKind || claims.TargetAddress != input.TargetAddress || claims.BootID != input.BootID || claims.InstallationGeneration != 1 || claims.AnnouncementGeneration != 3 {
			t.Fatalf("%s: claims=%+v err=%v", input.ResourceKind, claims, err)
		}
	}
	for name, change := range map[string]func(*CredentialInput){
		"loopback target":     func(v *CredentialInput) { v.TargetAddress = "127.0.0.1:445" },
		"metadata target":     func(v *CredentialInput) { v.TargetAddress = "169.254.169.254:445" },
		"link-local target":   func(v *CredentialInput) { v.TargetAddress = "[fe80::1]:445" },
		"route port mismatch": func(v *CredentialInput) { v.RouteID = "tcp:22" },
		"other machine":       func(v *CredentialInput) { v.ResourceID = "other" },
		"missing boot":        func(v *CredentialInput) { v.BootID = "" },
		"missing policy":      func(v *CredentialInput) { v.PolicyGeneration = 0 },
		"private exit target": func(v *CredentialInput) { v.ResourceKind = "machine_exit" },
		"machine service LAN": func(v *CredentialInput) { v.ResourceKind = "machine_service" },
	} {
		t.Run(name, func(t *testing.T) {
			bad := base
			bad.JTI += name
			change(&bad)
			if _, err := provider.SignCredential(bad); err == nil {
				t.Fatal("invalid binding signed")
			}
		})
	}
}
