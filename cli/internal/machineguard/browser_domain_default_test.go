//go:build linux || darwin || windows

package machineguard

import (
	"errors"
	"testing"
)

func TestGuardWithoutRecordedDomainServesNoBrowserAccess(t *testing.T) {
	state := t.TempDir()
	allowUnprivilegedDomainRecord(t)
	if _, err := localBrowserDomain(state); !errors.Is(err, ErrBrowserDomainUnset) {
		t.Fatalf("selected domain without a recorded default: %v", err)
	}
	status := (&guardServer{cfg: Config{StateDir: state}, trustReady: true}).runtimeStatus("1000")
	if status.BrowserDomain != "" || status.TrustReady {
		t.Fatalf("status without a domain = %+v", status)
	}
	if validName("laptop."+testBrowserDomain, "") {
		t.Fatal("a machine name was valid without a domain")
	}
}

func TestRecordingTheDefaultDomainKeepsOrReplacesIt(t *testing.T) {
	state := t.TempDir()
	recordTestDefaultDomain(t, state)
	if err := recordDefaultBrowserDomain(state, ""); err != nil {
		t.Fatal(err)
	}
	if domains, _ := loadBrowserDomains(state); domains.Default != testBrowserDomain {
		t.Fatalf("an empty domain replaced the recorded one: %q", domains.Default)
	}
	if err := recordDefaultBrowserDomain(state, "other.example.test"); err != nil {
		t.Fatal(err)
	}
	domains, err := loadBrowserDomains(state)
	if err != nil || domains.Default != "other.example.test" {
		t.Fatalf("replaced default = %+v, %v", domains, err)
	}
	if err := recordDefaultBrowserDomain(state, "com"); err == nil {
		t.Fatal("a public suffix was recorded as the deployment domain")
	}
}

func TestMachineNamesAreScopedToTheOwnersDomain(t *testing.T) {
	for _, name := range []string{"laptop." + testBrowserDomain, "studio-1." + testBrowserDomain} {
		if !validName(name, testBrowserDomain) {
			t.Fatalf("rejected %s", name)
		}
		if validName(name, "mynet.xyz") {
			t.Fatalf("accepted %s in another owner's domain", name)
		}
	}
	if !validSubdomainName("3000.laptop.mynet.xyz", "mynet.xyz") || validSubdomainName("3000.laptop.mynet.xyz", testBrowserDomain) {
		t.Fatal("port names must follow the owner's domain")
	}
}
