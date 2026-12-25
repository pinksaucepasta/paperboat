package limits

import "testing"

func TestWhatThePlansStartWith(t *testing.T) {
	free, pro := Default(Free).PlanSet, Default(Pro).PlanSet
	for _, plan := range []Plan{Free, Pro, Team} {
		if !Default(plan).Valid() {
			t.Errorf("%s starts with limits an admin could not save", plan)
		}
	}
	if free.RawTunnels != 0 || pro.RawTunnels == 0 || !pro.AtLeast(free) || free.AtLeast(pro) {
		t.Errorf("Free %+v, Pro %+v: TCP and UDP tunnels need Pro, and Pro includes all of Free", free, pro)
	}
	for name, change := range map[string]func(*PlanSet){
		"negative traffic":     func(s *PlanSet) { s.TrafficBytes = -1 },
		"no machine":           func(s *PlanSet) { s.Machines = 0 },
		"negative raw tunnels": func(s *PlanSet) { s.RawTunnels = -1 },
		"stopped when used up": func(s *PlanSet) { s.SlowMbit = 0 },
		"slower before than after the traffic is used up": func(s *PlanSet) { s.RelayMbit, s.SlowMbit = 1, 2 },
	} {
		bad := pro
		change(&bad)
		if bad.Valid() {
			t.Errorf("%s accepted", name)
		}
	}
}
