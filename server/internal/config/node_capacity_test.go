package config

import "testing"

func TestNodeCapacityDefaultsAndBounds(t *testing.T) {
	c := Default()
	if n := c.NodeCapacity; n.MonthlyTrafficBytes != 20_000_000_000_000 || n.TrafficWarnFraction != 0.8 || n.EdgeCPUWarnPercent != 50 || n.RelayRSSWarnBytes != 1<<30 {
		t.Fatalf("defaults = %+v", n)
	}
	if err := c.NodeCapacity.validate(); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*NodeCapacity){
		"tiny allowance":    func(n *NodeCapacity) { n.MonthlyTrafficBytes = 1 },
		"zero fraction":     func(n *NodeCapacity) { n.TrafficWarnFraction = 0 },
		"fraction over one": func(n *NodeCapacity) { n.TrafficWarnFraction = 1.5 },
		"cpu over 100":      func(n *NodeCapacity) { n.EdgeCPUWarnPercent = 101 },
		"tiny memory":       func(n *NodeCapacity) { n.RelayRSSWarnBytes = 10 },
		"in not below out":  func(n *NodeCapacity) { n.LoadInPercent = n.LoadOutPercent },
		"in zero":           func(n *NodeCapacity) { n.LoadInPercent = 0 },
		"out over 100":      func(n *NodeCapacity) { n.LoadOutPercent = 101 },
		"wildcard cap below one workspace's nodes": func(n *NodeCapacity) { n.EdgeWildcardMaxNodes = 7 },
	} {
		n := Default().NodeCapacity
		mutate(&n)
		if n.validate() == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if n := c.NodeCapacity; n.LoadOutPercent != 85 || n.LoadInPercent != 70 {
		t.Fatalf("load defaults %v/%v", n.LoadOutPercent, n.LoadInPercent)
	}
	r := Default().Retention
	if r.NodeCapacityDaily != 90*day {
		t.Fatalf("daily window %v", r.NodeCapacityDaily)
	}
	r.NodeCapacityDaily = 30 * day
	if r.validate(Default().UserMachines.ExpiredAccessSessionRetention) == nil {
		t.Fatal("a window shorter than a month's traffic was accepted")
	}
}
