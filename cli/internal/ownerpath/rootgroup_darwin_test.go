package ownerpath

import (
	"errors"
	"testing"
	"time"
)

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
		"members on own lines":  {"GroupMembership:\n root\nPrimaryGroupID: 1\n", rootUser, primary, true},
		"no GroupMembers":       {"GroupMembership: root\nPrimaryGroupID: 1\n", rootUser, primary, true},
		"native keys and plist": {"dsAttrTypeNative:accountPolicyData:\n <?xml version=\"1.0\"?>\n\t<string>a: b</string>\n" + stock, rootUser, primary, true},
		"not gid 1":             {"GroupMembership: root\nPrimaryGroupID: 20\n", rootUser, primary, false},
		"extra member":          {"GroupMembership: root alice\nPrimaryGroupID: 1\n", rootUser, primary, false},
		"extra member own line": {"GroupMembership:\n root\n alice\nPrimaryGroupID: 1\n", rootUser, primary, false},
		"extra member tab line": {"GroupMembership:\n root\n\talice\nPrimaryGroupID: 1\n", rootUser, primary, false},
		"no members":            {"GroupMembership:\nPrimaryGroupID: 1\n", rootUser, primary, false},
		"no record":             {"", rootUser, primary, false},
		"other GroupMembers":    {stock + "GroupMembers: 0A0B0C0D-0000-0000-0000-000000000001\n", rootUser, primary, false},
		"nested group":          {stock + "NestedGroups: ABCDEFAB-CDEF-ABCD-EFAB-CDEF00000050\n", rootUser, primary, false},
		"root GUID unread":      {stock, "", primary, false},
		"root GUID missing":     {stock, "No such key: GeneratedUID\n", primary, false},
		"other primary daemon":  {stock, rootUser, primary + "mallory 1\n", false},
		"padded primary daemon": {stock, rootUser, primary + "mallory 01\n", false},
		"spaced name":           {stock, rootUser, primary + "test user 1\n", false},
		"several values":        {stock, rootUser, primary + "mallory 20 1\n", false},
		"daemon not listed":     {stock, rootUser, "root 0\nalice 20\n", false},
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

func TestDaemonGroupIsReadAgainAfterAMinute(t *testing.T) {
	now, rootOnly, failed := time.Unix(1000, 0), true, errors.New("dscl took too long")
	ask := forAMinute(func() time.Time { return now }, func() (bool, error) { return rootOnly && failed == nil, failed })
	if ask() {
		t.Fatal("a failed first read was believed")
	}
	if failed = nil; !ask() {
		t.Fatal("not asked again after a failed first read")
	}
	rootOnly = false // somebody was added
	if now = now.Add(59 * time.Second); !ask() {
		t.Fatal("asked again within the minute")
	}
	failed = errors.New("dscl took too long")
	if now = now.Add(time.Second); !ask() {
		t.Fatal("a failed read took the last answer away")
	}
	if failed = nil; ask() {
		t.Fatal("a new member is not seen")
	}
}
