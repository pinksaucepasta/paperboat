package ownerpath

import "testing"

// wheel is never root-only; daemon is only while its record lists root alone, as stock macOS ships it.
func TestRootOnlyGroupNeedsDaemonWithRootAlone(t *testing.T) {
	for record, want := range map[string]bool{
		"GroupMembership: root\n":       true,
		"GroupMembership:\n root\n":     true,
		"GroupMembership: root alice\n": false,
		"GroupMembership: alice\n":      false,
		"GroupMembership:\n":            false,
		"No such key: GroupMembership":  false,
		"":                              false,
	} {
		if got := rootOnlyMembership(record); got != want {
			t.Errorf("%q: %v, want %v", record, got, want)
		}
	}
	before := daemonRootOnly
	defer func() { daemonRootOnly = before }()
	for _, rootOnly := range []bool{true, false} {
		daemonRootOnly = func() bool { return rootOnly }
		if RootOnlyGroup(0) || RootOnlyGroup(20) || RootOnlyGroup(1) != rootOnly {
			t.Fatalf("daemon root-only %v: wheel %v, staff %v, daemon %v", rootOnly, RootOnlyGroup(0), RootOnlyGroup(20), RootOnlyGroup(1))
		}
	}
	if !before() {
		t.Fatal("this Mac's daemon group is not root-only: /var/run would be refused")
	}
}
