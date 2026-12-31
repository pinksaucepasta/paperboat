//go:build darwin

package statedir

import (
	"errors"
	"strings"
	"sync"
	"testing"
)

type initgroupsCall struct {
	user string
	gid  int32
}

type initgroupsRecorder struct {
	ret     int32
	loadErr error
	calls   []initgroupsCall
}

func (r *initgroupsRecorder) fakeInitgroups(user string, gid int32) int32 {
	r.calls = append(r.calls, initgroupsCall{user: user, gid: gid})
	return r.ret
}

func installFakeInitgroups(t *testing.T, rec *initgroupsRecorder) {
	t.Helper()
	orig := libcInitgroups
	t.Cleanup(func() { libcInitgroups = orig })
	libcInitgroups = sync.OnceValues(func() (func(string, int32) int32, error) {
		if rec.loadErr != nil {
			return nil, rec.loadErr
		}
		return rec.fakeInitgroups, nil
	})
}

func TestSetLoginGroupsSuccess(t *testing.T) {
	rec := &initgroupsRecorder{ret: 0}
	installFakeInitgroups(t, rec)

	if err := setLoginGroups(Install{LoginUser: "alice", UID: 501, GID: 20}); err != nil {
		t.Fatalf("setLoginGroups: %v, want nil", err)
	}
	want := []initgroupsCall{{user: "alice", gid: 20}}
	if len(rec.calls) != len(want) {
		t.Fatalf("initgroups calls = %v, want %v", rec.calls, want)
	}
	for i := range want {
		if rec.calls[i] != want[i] {
			t.Fatalf("initgroups call %d = %v, want %v", i, rec.calls[i], want[i])
		}
	}
}

func TestSetLoginGroupsRefused(t *testing.T) {
	for _, ret := range []int32{1, -1} {
		t.Run(map[int32]string{1: "returns 1", -1: "returns -1"}[ret], func(t *testing.T) {
			rec := &initgroupsRecorder{ret: ret}
			installFakeInitgroups(t, rec)

			err := setLoginGroups(Install{LoginUser: "alice", UID: 501, GID: 20})
			if err == nil {
				t.Fatalf("setLoginGroups with initgroups=%d: nil error, want refusal", ret)
			}
			if !strings.Contains(err.Error(), "initgroups(3) refused the groups of alice") {
				t.Fatalf("setLoginGroups error = %q, want it to name initgroups(3) refusing alice's groups", err)
			}
			if len(rec.calls) != 1 || rec.calls[0] != (initgroupsCall{user: "alice", gid: 20}) {
				t.Fatalf("initgroups calls = %v, want exactly (alice, 20)", rec.calls)
			}
		})
	}
}

func TestSetLoginGroupsLoaderError(t *testing.T) {
	sentinel := errors.New("covR3mac02 loader exploded")
	rec := &initgroupsRecorder{loadErr: sentinel}
	installFakeInitgroups(t, rec)

	err := setLoginGroups(Install{LoginUser: "alice", UID: 501, GID: 20})
	if !errors.Is(err, sentinel) {
		t.Fatalf("setLoginGroups error = %v, want errors.Is(err, sentinel)", err)
	}
	if err != sentinel {
		t.Fatalf("setLoginGroups error = %v, want the loader error returned unwrapped", err)
	}
	if len(rec.calls) != 0 {
		t.Fatalf("initgroups calls = %v, want none when the loader fails", rec.calls)
	}
}
