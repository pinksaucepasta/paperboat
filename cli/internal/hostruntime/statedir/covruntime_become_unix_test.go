//go:build linux || darwin

package statedir

import (
	"errors"
	"slices"
	"testing"
)

func TestCovRuntimeSupplementaryGroups(t *testing.T) {
	origLookup, origID := accountGroupIDs, idGroups
	t.Cleanup(func() { accountGroupIDs, idGroups = origLookup, origID })

	cases := []struct {
		name       string
		lookupIDs  []string
		lookupErr  error
		idOutput   string
		idErr      error
		want       []int
		wantIDCall bool
	}{
		{
			name:       "lookup groups deduped and filtered, primary first, no fallback",
			lookupIDs:  []string{"200", "100", " 300\t", "-5", "bogus", "200", ""},
			want:       []int{100, 200, 300},
			wantIDCall: false,
		},
		{
			name:       "lookup failure falls back to id output",
			lookupErr:  errors.New("no such user"),
			idOutput:   "100 400 abc -1 500",
			want:       []int{100, 400, 500},
			wantIDCall: true,
		},
		{
			name:       "lookup returns only duplicates, fallback still runs",
			lookupIDs:  []string{"100", "100"},
			idOutput:   "700",
			want:       []int{100, 700},
			wantIDCall: true,
		},
		{
			name:       "id failure keeps primary only and ignores its output",
			lookupIDs:  []string{"100"},
			idOutput:   "400 500",
			idErr:      errors.New("id failed"),
			want:       []int{100},
			wantIDCall: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lookupUID := ""
			idCalls := 0
			idUID := 0
			accountGroupIDs = func(uid string) ([]string, error) {
				lookupUID = uid
				return tc.lookupIDs, tc.lookupErr
			}
			idGroups = func(uid int) ([]byte, error) {
				idUID = uid
				idCalls++
				return []byte(tc.idOutput), tc.idErr
			}
			got := supplementaryGroups(Install{UID: 1000, GID: 100})
			if !slices.Equal(got, tc.want) {
				t.Fatalf("groups = %v, want %v", got, tc.want)
			}
			if lookupUID != "1000" {
				t.Fatalf("lookup uid = %q, want %q", lookupUID, "1000")
			}
			if tc.wantIDCall && (idCalls != 1 || idUID != 1000) {
				t.Fatalf("id fallback calls=%d uid=%d, want 1 call with uid 1000", idCalls, idUID)
			}
			if !tc.wantIDCall && idCalls != 0 {
				t.Fatalf("id fallback called %d times, want never when lookup found extra groups", idCalls)
			}
		})
	}
}
