package statedir

import "testing"

// D12: an install record's account ids must fit its login user on each platform.
func TestCheckIdentity(t *testing.T) {
	for _, test := range []struct {
		goos     string
		userMode bool
		record   Install
		ok       bool
	}{
		{"linux", false, Install{LoginUser: "root", UID: 0, GID: 0}, true},
		{"linux", false, Install{LoginUser: "ana", UID: 1000, GID: 1000}, true},
		{"darwin", false, Install{LoginUser: "ana", UID: 501, GID: 20}, true},
		{"linux", false, Install{LoginUser: "ana", UID: 0, GID: 0}, false},
		{"linux", false, Install{LoginUser: "root", UID: 0, GID: 1000}, false},
		{"linux", false, Install{LoginUser: "ana", UID: 1000, GID: 0}, false},
		{"linux", false, Install{LoginUser: "root", UID: 1000, GID: 1000}, false},
		{"linux", false, Install{LoginUser: "ana", UID: -1, GID: -1}, false},
		{"linux", true, Install{LoginUser: "1000", UID: 1000, GID: 0}, true}, // docker run --user 1000
		{"linux", true, Install{LoginUser: "ana", UID: 0, GID: 0}, false},
		{"windows", false, Install{LoginUser: "ana", UID: -1, GID: -1, SID: "S-1-5-21-1-2-3-1001"}, true},
		{"windows", false, Install{LoginUser: "ana", UID: -1, GID: -1}, false},
		{"windows", false, Install{LoginUser: "ana", UID: 0, GID: 0, SID: "S-1-5-21-1-2-3-1001"}, false},
	} {
		if err := checkIdentity(test.record, test.goos, test.userMode); (err == nil) != test.ok {
			t.Errorf("%s %+v: err = %v, want ok %v", test.goos, test.record, err, test.ok)
		}
	}
}
