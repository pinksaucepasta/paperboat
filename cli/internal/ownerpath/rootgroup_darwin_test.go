package ownerpath

import "testing"

// wheel is never root-only; daemon is only while root alone belongs to it, as stock macOS ships it.
func TestRootOnlyGroupNeedsDaemonWithRootAlone(t *testing.T) {
	const rootUser = "GeneratedUID: FFFFEEEE-DDDD-CCCC-BBBB-AAAA00000000\n"
	const primary = "root    0\ndaemon  1\nalice   20\n"
	const stock = "AppleMetaNodeLocation: /Local/Default\nGroupMembers: FFFFEEEE-DDDD-CCCC-BBBB-AAAA00000000\n" +
		"GroupMembership: root\nPrimaryGroupID: 1\nRealName:\n System Services\nRecordName: daemon\n"
	for name, c := range map[string]struct {
		group, rootUser, primary string
		want                     bool
	}{
		"stock":                 {stock, rootUser, primary, true},
		"members on own lines":  {"GroupMembership:\n root\nRecordName: daemon\n", rootUser, primary, true},
		"no GroupMembers":       {"GroupMembership: root\n", rootUser, primary, true},
		"extra member":          {"GroupMembership: root alice\n", rootUser, primary, false},
		"extra member own line": {"GroupMembership:\n root\n alice\n", rootUser, primary, false},
		"no members":            {"GroupMembership:\n", rootUser, primary, false},
		"no record":             {"", rootUser, primary, false},
		"other GroupMembers":    {stock + "GroupMembers: 0A0B0C0D-0000-0000-0000-000000000001\n", rootUser, primary, false},
		"nested group":          {stock + "NestedGroups: ABCDEFAB-CDEF-ABCD-EFAB-CDEF00000050\n", rootUser, primary, false},
		"root GUID unread":      {stock, "", primary, false},
		"other primary daemon":  {stock, rootUser, primary + "mallory 1\n", false},
		"primary list unread":   {stock, rootUser, "", false},
	} {
		if got := daemonRootOnlyRecords(c.group, c.rootUser, c.primary); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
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
	// The real records parse: a stock Mac's daemon group is root's alone, or /var/run would be refused.
	if !before() {
		t.Fatal("this Mac's daemon group is not root-only by dscl")
	}
}
