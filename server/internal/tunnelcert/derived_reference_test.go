package tunnelcert

import (
	"context"
	"testing"
)

func TestDerivedReferenceSourceResolvesDerivedValuesThenEnvironment(t *testing.T) {
	name, err := EnvironmentReferenceName("PAPERBOAT_CERT_SECRET_", "secret://paperboat/master")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(name, "environment-master-key")
	secrets := DerivedReferenceSource(map[string]string{"state:certificate_master_key": "derived-master-key"})
	for reference, want := range map[string]string{
		"state:certificate_master_key": "derived-master-key",
		"secret://paperboat/master":    "environment-master-key",
	} {
		if got, err := secrets.Resolve(context.Background(), reference); err != nil || string(got) != want {
			t.Fatalf("%s: %q %v", reference, got, err)
		}
	}
	if _, err := secrets.Resolve(context.Background(), "secret://missing"); err == nil {
		t.Fatal("an unknown reference resolved")
	}
}
