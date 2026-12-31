package policy

import (
	"slices"
	"strings"
	"testing"
)

func service(id string) Target { return Target{Kind: "service", ID: id} }

func TestServiceTargetsCompileAndRefuse(t *testing.T) {
	cases := []struct{ dst, action, code string }{
		{`service:db1/nope`, "private_access", "unknown_service"},
		{`service:nope/nas`, "private_access", "unknown_machine"},
		{`service:db1`, "private_access", "invalid_target"},
		{`service:db1/`, "private_access", "invalid_target"},
		{`service:*`, "exec", "action_not_for_target"},
		{`service:db1/nas", "machine:db1`, "private_access", "mixed_targets"},
		{`service:db1/nas`, "exit_node", "action_not_for_target"},
	}
	for _, c := range cases {
		src := `{"allow_private_access": true, "rules": [{"src": ["*"], "dst": ["` + c.dst + `"], "allow": ["` + c.action + `"]}]}`
		_, _, errs := Validate([]byte(src), team(), Limits{})
		if !slices.ContainsFunc(errs, func(e Error) bool { return e.Code == c.code }) {
			t.Errorf("%s %s: errors %v, want %s", c.dst, c.action, errs, c.code)
		}
	}
	for src, code := range map[string]string{
		`{"rules": [{"src": ["*"], "dst": ["machine:*"], "allow": ["publish_service"]}]}`: "deny_only",
		`{"rules": [{"src": ["*"], "dst": ["machine:*"], "allow": ["public_tunnel"]}]}`:   "deny_only",
		`{"rules": [{"src": ["*"], "dst": ["machine:*"], "deny": ["exit_node"]}]}`:        "allow_only",
	} {
		_, _, errs := Validate([]byte(src), team(), Limits{})
		if !slices.ContainsFunc(errs, func(e Error) bool { return e.Code == code }) {
			t.Errorf("%s: errors %v, want %s", src, errs, code)
		}
	}
	// "*" never includes the network actions.
	c := mustCompile(t, `{"rules": [{"src": ["*"], "dst": ["machine:*"], "allow": ["*"]}]}`, team())
	if c.Decide("bo", machine("m-runner"), ActionExitNode, 0).Allowed {
		t.Fatal("* gave exit_node")
	}
}

// A new service is reachable by its publisher only; others need a service: rule. A machine private_access rule
// never reaches the LAN services the machine publishes.
func TestServiceReachIsPublisherOnlyUntilARuleAllows(t *testing.T) {
	c := mustCompile(t, `{"allow_private_access": true, "rules": [{"src": ["*"], "dst": ["machine:*"], "allow": ["private_access"], "ports": ["1-65535"]}]}`, team())
	for _, x := range []struct {
		account, service string
		want             bool
		reason           string
	}{
		{"bo", "sv-nas", true, "owner"},
		{"cy", "sv-nas", false, "no_rule"},
		{"ana", "sv-nas", false, "no_rule"},
		{"cy", "sv-lan", true, "owner"},
		{"bo", "sv-lan", false, "no_rule"},
		// a port service is a name only; its publisher has no service default
		{"ana", "sv-app", false, "no_rule"},
	} {
		if d := c.Decide(x.account, service(x.service), ActionPrivateAccess, 445); d.Allowed != x.want || d.Reason != x.reason {
			t.Errorf("%s on %s: %+v, want %v %s", x.account, x.service, d, x.want, x.reason)
		}
	}

	src := `{"allow_private_access": %s, "rules": [
		{"src": ["user:cy@example.test"], "dst": ["service:db1/*"], "allow": ["private_access"]},
		{"src": ["user:ana@example.test"], "dst": ["service:*"], "allow": ["private_access"], "ports": [22, 445]},
		{"src": ["user:bo@example.test"], "dst": ["service:db1/nas"], "deny": ["private_access"], "ports": [22]}]}`
	c = mustCompile(t, strings.Replace(src, "%s", "true", 1), team())
	for _, x := range []struct {
		account, service string
		port             int
		want             bool
		reason           string
	}{
		{"cy", "sv-nas", 9, true, "rule"}, // a service rule without ports covers every port
		{"cy", "sv-nas", 0, true, "rule"},
		{"cy", "sv-lan", 9, true, "owner"},
		{"ana", "sv-lan", 445, true, "rule"},
		{"ana", "sv-lan", 80, false, "port_not_allowed"},
		{"bo", "sv-nas", 445, true, "owner"},
		{"bo", "sv-nas", 22, false, "denied_by_rule"}, // a deny beats the publisher on its ports
		{"bo", "sv-nas", 0, true, "owner"},
	} {
		if d := c.Decide(x.account, service(x.service), ActionPrivateAccess, x.port); d.Allowed != x.want || d.Reason != x.reason {
			t.Errorf("%s on %s:%d: %+v, want %v %s", x.account, x.service, x.port, d, x.want, x.reason)
		}
	}
	off := mustCompile(t, strings.Replace(src, "%s", "false", 1), team())
	if d := off.Decide("cy", service("sv-nas"), ActionPrivateAccess, 9); d.Reason != "private_access_off" {
		t.Errorf("team switch off: %+v", d)
	}
	if d := off.Decide("bo", service("sv-nas"), ActionPrivateAccess, 445); !d.Allowed {
		t.Errorf("the switch does not take a publisher's own service: %+v", d)
	}
	all := mustCompile(t, `{"rules": [{"src": ["user:bo@example.test"], "dst": ["service:db1/nas"], "deny": ["private_access"]}]}`, team())
	if d := all.Decide("bo", service("sv-nas"), ActionPrivateAccess, 0); d.Allowed {
		t.Errorf("a deny on every port takes the service from its publisher: %+v", d)
	}
}

func TestServiceTargetsWithQualifiedMachineNames(t *testing.T) {
	inv := team()
	inv.Machines = append(inv.Machines, Machine{ID: "m-web1b", Alias: "web1", PersonalOwner: "bo"})
	inv.Services = append(inv.Services, Service{ID: "sv-lan-b", Name: "lan", MachineID: "m-web1b", Kind: "subnet", Publisher: "bo"})
	_, _, errs := Validate([]byte(`{"rules": [{"src": ["*"], "dst": ["service:web1/lan"], "allow": ["private_access"]}]}`), inv, Limits{})
	if !slices.ContainsFunc(errs, func(e Error) bool { return e.Code == "ambiguous_machine" }) {
		t.Fatalf("ambiguous alias: %v", errs)
	}
	c := mustCompile(t, `{"allow_private_access": true, "rules": [{"src": ["user:ana@example.test"], "dst": ["service:cy@example.test/web1/lan", "service:BO@example.test/web1/*"], "allow": ["private_access"]}],
		"tests": [{"src": "user:ana@example.test", "dst": "service:cy@example.test/web1/lan", "allow": ["private_access:22"]}]}`, inv)
	if !c.Decide("ana", service("sv-lan"), ActionPrivateAccess, 22).Allowed || !c.Decide("ana", service("sv-lan-b"), ActionPrivateAccess, 22).Allowed {
		t.Fatal("qualified service targets")
	}
	if got := c.x.targetLabel(service("sv-lan-b")); got != "service:bo@example.test/web1/lan" {
		t.Fatalf("label %q", got)
	}
}

func TestServiceTestsBlock(t *testing.T) {
	_, _, errs := Validate([]byte(`{"tests": [
		{"src": "user:bo@example.test", "dst": "service:db1/nas", "allow": ["private_access:22"]},
		{"src": "user:cy@example.test", "dst": "service:db1/nas", "deny": ["private_access", "private_access:22"]}]}`), team(), Limits{})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	_, _, errs = Validate([]byte(`{"tests": [
		{"src": "user:cy@example.test", "dst": "service:db1/nas", "allow": ["private_access:22"]},
		{"src": "user:cy@example.test", "dst": "service:db1/*", "allow": ["private_access"]}]}`), team(), Limits{})
	if got := codes(errs); !slices.Equal(got, []string{"/tests/0/allow/0 test_failed", "/tests/1/dst unknown_target"}) {
		t.Fatal(got)
	}
}

func TestExitNodeOwnerAndRules(t *testing.T) {
	c := mustCompile(t, `{"rules": [{"src": ["user:ana@example.test"], "dst": ["machine:runner"], "allow": ["exit_node"]}]}`, team())
	for _, x := range []struct {
		account, machine string
		want             bool
	}{
		{"cy", "m-web1", true}, // personal owner, in the team too
		{"ana", "m-web1", false},
		{"ana", "m-runner", true},
		{"bo", "m-runner", false}, // team machine: rules only
		{"bo", "m-db1", false},
	} {
		if got := c.Decide(x.account, machine(x.machine), ActionExitNode, 0).Allowed; got != x.want {
			t.Errorf("%s exit %s: %v, want %v", x.account, x.machine, got, x.want)
		}
	}
	p := mustCompile(t, `{"rules": []}`, personal())
	if !p.Decide("ana", machine("m-laptop"), ActionExitNode, 0).Allowed {
		t.Fatal("personal owner exit node")
	}
}

func TestPublishServiceDefaultAndDeny(t *testing.T) {
	c := mustCompile(t, `{"rules": [{"src": ["role:member"], "dst": ["machine:runner", "machine:web1"], "deny": ["publish_service"]}]}`, team())
	for _, x := range []struct {
		account, machine string
		want             bool
		reason           string
	}{
		{"bo", "m-db1", true, "manager"},
		{"bo", "m-runner", false, "denied_by_rule"}, // role:member is every member
		// web1 is cy's personal machine: its home policy is cy's, not the team's
		{"cy", "m-web1", true, "manager"},
	} {
		if d := c.Decide(x.account, machine(x.machine), ActionPublishService, 0); d.Allowed != x.want || d.Reason != x.reason {
			t.Errorf("%s publish on %s: %+v", x.account, x.machine, d)
		}
	}
	inv := team()
	inv.Machines[2].Off = []string{ActionPublishService}
	c = mustCompile(t, `{"rules": []}`, inv)
	if c.Decide("cy", machine("m-web1"), ActionPublishService, 0).Allowed {
		t.Fatal("the home policy's deny for everyone (Off) holds in the team")
	}
	p := mustCompile(t, `{"rules": [{"src": ["*"], "dst": ["machine:ci"], "deny": ["publish_service"]}]}`, personal())
	if p.Decide("ana", machine("m-ci"), ActionPublishService, 0).Allowed || !p.Decide("ana", machine("m-laptop"), ActionPublishService, 0).Allowed {
		t.Fatal("personal publish deny")
	}
}

func TestPublicTunnelFollowsTunnelManageUntilDenied(t *testing.T) {
	c := mustCompile(t, `{"rules": [
		{"src": ["*"], "dst": ["machine:runner", "machine:db1", "machine:web1"], "allow": ["tunnel_manage"]},
		{"src": ["*"], "dst": ["machine:db1"], "deny": ["public_tunnel"]}]}`, team())
	for _, x := range []struct {
		account, machine string
		want             bool
		reason           string
	}{
		{"bo", "m-runner", true, "rule"},
		{"bo", "m-db1", false, "denied_by_rule"},
		{"cy", "m-web1", true, "rule"}, // cy's own personal machine
		{"bo", "m-web1", false, "no_rule"},
	} {
		if d := c.Decide(x.account, machine(x.machine), ActionPublicTunnel, 0); d.Allowed != x.want || d.Reason != x.reason {
			t.Errorf("%s public tunnel on %s: %+v", x.account, x.machine, d)
		}
	}
	if !c.Decide("bo", machine("m-db1"), ActionTunnelManage, 0).Allowed {
		t.Error("denying public tunnels took the private ones too")
	}
	inv := team()
	inv.Machines[2].Off = []string{ActionPublicTunnel}
	c = mustCompile(t, `{"rules": [{"src": ["*"], "dst": ["machine:web1"], "allow": ["tunnel_manage"]}]}`, inv)
	if c.Decide("cy", machine("m-web1"), ActionPublicTunnel, 0).Allowed {
		t.Error("the home policy's deny (Off) holds in the team")
	}
	if c = mustCompile(t, `{"rules": []}`, team()); c.Decide("bo", machine("m-runner"), ActionPublicTunnel, 0).Allowed {
		t.Error("public without tunnel_manage")
	}
	p := mustCompile(t, `{"rules": [{"src": ["*"], "dst": ["machine:ci"], "deny": ["public_tunnel"]}]}`, personal())
	if p.Decide("ana", machine("m-ci"), ActionPublicTunnel, 0).Allowed || !p.Decide("ana", machine("m-laptop"), ActionPublicTunnel, 0).Allowed {
		t.Error("personal public tunnel deny")
	}
}

func TestServiceRowsAndStoredNames(t *testing.T) {
	src := `{"allow_private_access": true, "rules": [
		{"src": ["*"], "dst": ["service:db1/nas", "service:web1/*", "service:*"], "allow": ["private_access"]},
		{"src": ["*"], "dst": ["service:db1/nas"], "deny": ["private_access"], "ports": [22]}]}`
	c := mustCompile(t, src, team())
	var got []string
	for _, r := range c.Store().Rows {
		got = append(got, r.TargetKind+":"+r.TargetID+" "+portsLabel(r.Ports))
	}
	want := []string{"service:sv-nas 1-65535", "machine_services:m-web1 1-65535", "all_services: 1-65535", "service:sv-nas 22"}
	if !slices.Equal(got, want) {
		t.Fatalf("rows %v, want %v", got, want)
	}

	in, err := Internalize([]byte(src), team())
	if err != nil || !strings.Contains(string(in), `"service:#sv-nas"`) || !strings.Contains(string(in), `"service:#m-web1/*"`) || !strings.Contains(string(in), `"service:*"`) {
		t.Fatalf("%v\n%s", err, in)
	}
	inv := team()
	inv.Machines[0].Alias = "db9"
	out, err := Externalize(in, inv)
	if err != nil || !strings.Contains(string(out), `"service:db9/nas"`) || !strings.Contains(string(out), `"service:web1/*"`) {
		t.Fatalf("rename: %v\n%s", err, out)
	}
	// Unpublished with a deny on it: the deny stays and names the target, the allow goes.
	gone := inv
	gone.Services = slices.Clone(inv.Services)
	gone.Services[0] = Service{ID: "sv-nas", MachineID: gone.Services[0].MachineID, Kind: "host", Target: "192.168.1.10", Gone: true}
	gone.Services = append(gone.Services, Service{ID: "sv-new", Name: "nas", MachineID: gone.Services[0].MachineID, Kind: "host", Target: "192.168.1.10", Publisher: "bo"})
	out, err = Externalize(in, gone)
	if err != nil || strings.Contains(string(out), "/nas") || strings.Count(string(out), `"service:db9/192.168.1.10"`) != 1 {
		t.Fatalf("unpublished with a deny: %v\n%s", err, out)
	}
	if d := mustCompile(t, string(out), gone).Decide("cy", service("sv-new"), ActionPrivateAccess, 22); d.Reason != "denied_by_rule" {
		t.Fatalf("published again: %+v", d)
	}
	if again, err := Internalize(out, gone); err != nil || !strings.Contains(string(again), `"service:#sv-nas"`) {
		t.Fatalf("stored again: %v\n%s", err, again)
	}
	if _, _, errs := Validate([]byte(`{"rules": [{"src": ["*"], "dst": ["service:db9/192.168.1.10"], "allow": ["private_access"]}]}`), gone, Limits{}); !slices.ContainsFunc(errs, func(e Error) bool { return e.Code == "unknown_service" }) {
		t.Fatalf("an allow on what is not published: %v", errs)
	}
	// Without a deny it drops out of the file; a later service of the same name never inherits its rule.
	inv.Services = inv.Services[1:]
	out, err = Externalize(in, inv)
	if err != nil || strings.Contains(string(out), "nas") || strings.Count(string(out), `"src"`) != 1 {
		t.Fatalf("unpublished: %v\n%s", err, out)
	}
}

func TestServiceScopesAndReach(t *testing.T) {
	inv := team()
	inv.Recipes = []Recipe{{ID: "r1", Creator: "cy", Reach: []ScopeEntry{{Dst: []string{"service:db1/nas"}, Allow: []string{"private_access"}, Ports: []PortRange{{From: 445, To: 445}}}}}}
	c := mustCompile(t, `{"allow_private_access": true, "rules": [{"src": ["*"], "dst": ["service:*"], "allow": ["private_access"]}]}`, inv)
	if !c.DecideRecipe("r1", "cy", service("sv-nas"), ActionPrivateAccess, 445).Allowed {
		t.Fatal("reach covers the service port")
	}
	if d := c.DecideRecipe("r1", "cy", service("sv-nas"), ActionPrivateAccess, 22); d.Reason != "outside_recipe_reach" {
		t.Fatalf("%+v", d)
	}
	rows, errs := c.ScopeRows([]ScopeEntry{{Dst: []string{"service:web1/*"}, Allow: []string{"private_access"}}})
	if len(errs) > 0 || len(rows) != 1 || rows[0].TargetKind != "machine_services" || rows[0].TargetID != "m-web1" || portsLabel(rows[0].Ports) != "1-65535" {
		t.Fatalf("%+v %v", rows, errs)
	}
	if errs := c.ValidateScope([]ScopeEntry{{Dst: []string{"machine:db1"}, Allow: []string{"publish_service"}}}); len(errs) == 0 || errs[0].Code != "deny_only" {
		t.Fatalf("publish_service in a scope: %v", errs)
	}
}

// A port has several names: a deny on any of them closes it under all.
func TestAPortDenyHoldsUnderEveryName(t *testing.T) {
	inv := team()
	i := slices.IndexFunc(inv.Services, func(s Service) bool { return s.ID == "sv-app" })
	inv.Services[i].Port = 3000
	app := inv.Services[i]
	allow := `{"src": ["*"], "dst": ["machine:*"], "allow": ["private_access"], "ports": ["1-65535"]}, {"src": ["*"], "dst": ["service:*"], "allow": ["private_access"]}`
	decide := func(deny string, target Target, port int) Decision {
		t.Helper()
		return mustCompile(t, `{"allow_private_access": true, "rules": [`+allow+deny+`]}`, inv).Decide("cy", target, ActionPrivateAccess, port)
	}
	name := inv.Machines[slices.IndexFunc(inv.Machines, func(m Machine) bool { return m.ID == app.MachineID })].Alias
	onService := `, {"src": ["*"], "dst": ["service:` + name + `/` + app.Name + `"], "deny": ["private_access"]}`
	onMachine := `, {"src": ["*"], "dst": ["machine:` + name + `"], "deny": ["private_access"], "ports": [3000]}`
	for _, x := range []struct {
		deny   string
		target Target
		port   int
		want   bool
	}{
		{"", machine(app.MachineID), 3000, true}, {"", service(app.ID), 3000, true},
		{onService, machine(app.MachineID), 3000, false}, {onService, machine(app.MachineID), 3001, true},
		{onMachine, service(app.ID), 3000, false}, {onMachine, service(app.ID), 0, false}, {onMachine, machine(app.MachineID), 3001, true},
	} {
		if got := decide(x.deny, x.target, x.port); got.Allowed != x.want || !x.want && got.Reason != "denied_by_rule" {
			t.Errorf("deny %q, %+v port %d: %+v, want allowed %v", x.deny, x.target, x.port, got, x.want)
		}
	}
}

// lanInventory is team() with a range on cy's network and two devices of it published on their own: cam in the range, nas on
// another machine.
func lanInventory() Inventory {
	inv := team()
	inv.Services[0].Target, inv.Services[1].Target = "192.168.31.60", "192.168.31.0/24"
	inv.Services = append(inv.Services, Service{ID: "sv-cam", Name: "cam", MachineID: "m-web1", Kind: "host", Target: "192.168.31.50", Publisher: "cy"})
	return inv
}

func TestAddressTargetsAreChecked(t *testing.T) {
	for dst, code := range map[string]string{
		"service:web1/lan/192.168.31.50":                   "",
		"service:web1/lan/192.168.31.0/28":                 "",
		"service:web1/lan/192.168.31.0/24":                 "",
		"service:cy@example.test/web1/lan/192.168.31.50":   "",
		"service:cy@example.test/web1/lan/192.168.31.0/28": "",
		"service:web1/lan/192.168.32.50":                   "invalid_address", // outside
		"service:web1/lan/192.168.0.0/16":                  "invalid_address", // wider
		"service:web1/lan/192.168.31.5/28":                 "invalid_address", // host bits
		"service:web1/lan/192.168.31.50/32":                "invalid_address", // an IP is written alone
		"service:web1/lan/::ffff:192.168.31.50":            "invalid_address",
		"service:web1/lan/fd00::1":                         "invalid_address",
		"service:web1/lan/192.168.31":                      "invalid_address",
		"service:web1/lan/*":                               "invalid_address",
		"service:db1/nas/192.168.31.60":                    "invalid_address", // a Device
		"service:runner/app/192.168.31.60":                 "invalid_address", // an App
		"service:web1/*/192.168.31.50":                     "invalid_target",
		"service:*/192.168.31.50":                          "invalid_target",
		"service:web1/nope/192.168.31.50":                  "unknown_service",
		"service:web1/nope/192.168.31.0/28":                "unknown_service",
		"service:nope/lan/192.168.31.50":                   "unknown_machine",
		"service:web1/192.168.31.50":                       "unknown_service",
	} {
		_, _, errs := Validate([]byte(`{"allow_private_access": true, "rules": [{"src": ["*"], "dst": ["`+dst+`"], "allow": ["private_access"], "ports": [22]}]}`), lanInventory(), Limits{})
		if code == "" && len(errs) > 0 || code != "" && !slices.Equal(codes(errs), []string{"/rules/0/dst/0 " + code}) {
			t.Errorf("%s: %v, want %q", dst, errs, code)
		}
		if code == "invalid_address" && !strings.Contains(errs[0].Message, dst) {
			t.Errorf("%s: the message does not name the entry: %s", dst, errs[0].Message)
		}
	}
}

// A rule on addresses of a network is about them, whichever way they are named: an allow opens nothing beside them, a deny
// closes them for whoever has the network, as a deny on a Device there does.
func TestAddressRulesDecide(t *testing.T) {
	const net = `"service:web1/lan`
	allow := func(dst, more string) string {
		return `{"src": ["user:bo@example.test"], "dst": [` + dst + `"], "allow": ["private_access"]` + more + `}`
	}
	deny := func(dst, more string) string {
		return `{"src": ["user:bo@example.test"], "dst": [` + dst + `"], "deny": ["private_access"]` + more + `}`
	}
	for _, x := range []struct {
		name  string
		rules []string
		at    string // address or range; "" the network
		port  int
		want  bool
	}{
		{"one IP", []string{allow(net+"/192.168.31.50", "")}, "192.168.31.50", 22, true},
		{"one IP, the next one", []string{allow(net+"/192.168.31.50", "")}, "192.168.31.51", 22, false},
		{"one IP, the network is seen", []string{allow(net+"/192.168.31.50", "")}, "", 0, true},
		{"one IP, its port", []string{allow(net+"/192.168.31.50", `, "ports": [22]`)}, "192.168.31.50", 22, true},
		{"one IP, another port", []string{allow(net+"/192.168.31.50", `, "ports": [22]`)}, "192.168.31.50", 80, false},
		{"a range", []string{allow(net+"/192.168.31.0/28", "")}, "192.168.31.15", 22, true},
		{"a range, after it", []string{allow(net+"/192.168.31.0/28", "")}, "192.168.31.16", 22, false},
		{"the network without one IP", []string{allow(net, ""), deny(net+"/192.168.31.50", "")}, "192.168.31.50", 22, false},
		{"the network without one IP, the next", []string{allow(net, ""), deny(net+"/192.168.31.50", "")}, "192.168.31.51", 22, true},
		{"the network without a port of one IP", []string{allow(net, ""), deny(net+"/192.168.31.50", `, "ports": [80]`)}, "192.168.31.50", 22, true},
		{"a range without one IP", []string{allow(net+"/192.168.31.48/28", ""), deny(net+"/192.168.31.50", "")}, "192.168.31.50", 22, false},
		{"a range without one IP, the next", []string{allow(net+"/192.168.31.48/28", ""), deny(net+"/192.168.31.50", "")}, "192.168.31.51", 22, true},
		{"one IP of a denied range", []string{allow(net+"/192.168.31.50", ""), deny(net+"/192.168.31.48/28", "")}, "192.168.31.50", 22, false},
		{"one denied IP: nothing is left to see", []string{allow(net+"/192.168.31.50", ""), deny(net+"/192.168.31.50", "")}, "", 0, false},
		{"one IP of a denied network", []string{allow(net+"/192.168.31.50", ""), deny(net, "")}, "192.168.31.50", 22, false},
		{"the network without a Device", []string{allow(net, ""), deny(`"service:web1/cam`, "")}, "192.168.31.50", 22, false},
	} {
		c := mustCompile(t, `{"allow_private_access": true, "rules": [`+strings.Join(x.rules, ",")+`]}`, lanInventory())
		if d := c.Decide("bo", Target{Kind: "service", ID: "sv-lan", Range: x.at}, ActionPrivateAccess, x.port); d.Allowed != x.want {
			t.Errorf("%s: %+v, want allowed %v", x.name, d, x.want)
		}
	}
	// The Device at a denied IP is closed too, also to who published it; the rule on an IP opens no Device.
	c := mustCompile(t, `{"allow_private_access": true, "rules": [{"src": ["user:cy@example.test"], "dst": ["service:web1/lan/192.168.31.50"], "deny": ["private_access"]}, `+allow(net+"/192.168.31.50", "")+`],
	 "tests": [{"src": "user:bo@example.test", "dst": "service:web1/lan/192.168.31.50", "allow": ["private_access:22"]},
	  {"src": "user:bo@example.test", "dst": "service:web1/lan/192.168.31.51", "deny": ["private_access"]}]}`, lanInventory())
	if d := c.Decide("cy", service("sv-cam"), ActionPrivateAccess, 22); d.Reason != "denied_by_rule" {
		t.Errorf("the Device at a denied IP: %+v", d)
	}
	if d := c.Decide("bo", service("sv-cam"), ActionPrivateAccess, 22); d.Allowed {
		t.Errorf("a rule on an IP opened a Device: %+v", d)
	}
	if who := c.WhoCan(service("sv-lan"), ActionPrivateAccess); len(who) != 2 || who[0].Target != "service:web1/lan/192.168.31.50" || who[1].Target != "service:web1/lan" {
		t.Errorf("who can: %+v", who)
	}
	// bo published nas; of web1 the network is known, not the Device in it.
	if seen := c.SeenBy("bo").x.inv.Services; len(seen) != 2 || seen[0].ID != "sv-nas" || seen[1].ID != "sv-lan" {
		t.Errorf("seen: %+v", seen)
	}
}

func TestAddressRulesAreStoredAndCompared(t *testing.T) {
	inv := lanInventory()
	src := `{"allow_private_access": true, "rules": [{"src": ["user:bo@example.test"], "dst": ["service:web1/lan"], "allow": ["private_access"]},
	 {"src": ["user:bo@example.test"], "dst": ["service:web1/lan/192.168.31.50", "service:web1/lan/192.168.31.0/28"], "deny": ["private_access"]}]}`
	c := mustCompile(t, src, inv)
	if rows := c.Store().Rows; rows[1].TargetID != "sv-lan" || rows[1].TargetRange != "192.168.31.50" || rows[2].TargetRange != "192.168.31.0/28" || rows[0].TargetRange != "" {
		t.Fatalf("%+v", rows)
	}
	before := mustCompile(t, `{"allow_private_access": true, "rules": [{"src": ["user:bo@example.test"], "dst": ["service:web1/lan"], "allow": ["private_access"]}]}`, inv)
	var got []string
	for _, x := range Changes(before, c) {
		got = append(got, x.Change+" "+x.Target+" "+x.Ports)
	}
	if !slices.Equal(got, []string{"lost service:web1/lan/192.168.31.0/28 1-65535", "lost service:web1/lan/192.168.31.50 1-65535"}) {
		t.Fatalf("changes %v", got)
	}
	if again := Changes(c, c); len(again) != 0 {
		t.Fatalf("changes of the same policy: %+v", again)
	}
	in, err := Internalize([]byte(src), inv)
	if err != nil || !strings.Contains(string(in), `"service:#sv-lan/192.168.31.50"`) || !strings.Contains(string(in), `"service:#sv-lan/192.168.31.0/28"`) {
		t.Fatalf("%v\n%s", err, in)
	}
	inv.Services[1].Name = "office"
	out, err := Externalize(in, inv)
	if err != nil || !strings.Contains(string(out), `"service:web1/office/192.168.31.50"`) || !strings.Contains(string(out), `"service:web1/office/192.168.31.0/28"`) || LosesDeny(in, inv) {
		t.Fatalf("renamed: %v\n%s", err, out)
	}
	// Unpublished, the denies stay and hold for the Device published there, and the file can be stored again.
	inv.Services[1] = Service{ID: "sv-lan", MachineID: "m-web1", Kind: "subnet", Target: "192.168.31.0/24", Gone: true}
	out, err = Externalize(in, inv)
	if err != nil || !strings.Contains(string(out), `"service:web1/192.168.31.0/24/192.168.31.50"`) || strings.Contains(string(out), `"allow"`) {
		t.Fatalf("unpublished: %v\n%s", err, out)
	}
	if d := mustCompile(t, string(out), inv).Decide("bo", service("sv-cam"), ActionPrivateAccess, 22); d.Reason != "denied_by_rule" {
		t.Fatalf("unpublished: %+v", d)
	}
	if again, err := Internalize(out, inv); err != nil || !strings.Contains(string(again), `"service:#sv-lan/192.168.31.0/28"`) {
		t.Fatalf("stored again: %v\n%s", err, again)
	}
}

// A deny on a Device closes its IP to whoever has the network: the changes and what somebody can do say so.
func TestADeniedDeviceIsLeftOutOfItsNetwork(t *testing.T) {
	inv := lanInventory()
	const allow = `{"src": ["user:bo@example.test"], "dst": ["service:web1/lan"], "allow": ["private_access"]}`
	before := mustCompile(t, `{"allow_private_access": true, "rules": [`+allow+`]}`, inv)
	c := mustCompile(t, `{"allow_private_access": true, "rules": [`+allow+`,
	 {"src": ["user:bo@example.test", "user:cy@example.test"], "dst": ["service:web1/cam"], "deny": ["private_access"], "ports": [22]},
	 {"src": ["user:bo@example.test"], "dst": ["service:web1/lan/192.168.31.0/28"], "deny": ["private_access"]}]}`, inv)
	except := func(c Compiled, account string) []string {
		for _, a := range c.WhatCan(account) {
			if a.Target == "service:web1/lan" {
				return a.Except
			}
		}
		t.Fatalf("%s: the network is not listed", account)
		return nil
	}
	if got := except(c, "bo"); !slices.Equal(got, []string{"service:web1/lan/192.168.31.0/28", "service:web1/cam 22"}) {
		t.Errorf("bo reaches the network except %q", got)
	}
	if got := except(c, "cy"); !slices.Equal(got, []string{"service:web1/cam 22"}) { // who published it
		t.Errorf("cy reaches the network except %q", got)
	}
	if got := except(before, "bo"); got != nil {
		t.Errorf("nothing is denied, except %q", got)
	}
	var lost []string
	for _, x := range Changes(before, c) {
		if strings.HasPrefix(x.Target, "service:web1/lan") {
			lost = append(lost, x.Change+" "+x.Subject+" "+x.Target+" "+x.Ports)
		}
	}
	for _, want := range []string{"lost user:bo@example.test service:web1/lan/192.168.31.50 1-65535", "gained user:bo@example.test service:web1/lan/192.168.31.50 1-21,23-65535",
		"lost user:bo@example.test service:web1/lan/192.168.31.0/28 1-65535", "lost user:cy@example.test service:web1/lan/192.168.31.50 1-65535"} {
		if !slices.Contains(lost, want) {
			t.Errorf("the changes leave out %q: %q", want, lost)
		}
	}
}

// What the server stores of a scope without ports is what DecideToken explains.
func TestScopesWithoutPortsStoreTheDefault(t *testing.T) {
	c := mustCompile(t, `{"tags": {"tag:ci": ["machine:runner"]}}`, team())
	for dst, want := range map[string]string{"machine:db1": "80,443,1024-65535", "machine:*": "80,443,1024-65535", "tag:ci": "80,443,1024-65535", "service:db1/nas": "1-65535"} {
		scope := []ScopeEntry{{Dst: []string{dst}, Allow: []string{"private_access"}}}
		rows, errs := c.TokenScopeRows(scope)
		grants, _ := c.compileScope(scope, false)
		if len(errs) > 0 || portsLabel(rows[0].Ports) != want || portsLabel(grants[0].Ports) != want {
			t.Errorf("%s: %v, stored %v, explained %v, want %s", dst, errs, rows, grants, want)
		}
	}
}

func TestAddressesInScopes(t *testing.T) {
	inv := lanInventory()
	inv.Tokens = []Token{{ID: "t1", Creator: "cy", Scope: []ScopeEntry{{Dst: []string{"service:web1/lan/192.168.31.50"}, Allow: []string{"private_access"}}}}}
	c := mustCompile(t, `{"allow_private_access": true}`, inv)
	for at, want := range map[string]bool{"192.168.31.50": true, "192.168.31.51": false, "": true} {
		if d := c.DecideToken("t1", "cy", Target{Kind: "service", ID: "sv-lan", Range: at}, ActionPrivateAccess, 22); d.Allowed != want || !want && d.Reason != "outside_token_scope" {
			t.Errorf("%q: %+v, want allowed %v", at, d, want)
		}
	}
	if rows, errs := c.TokenScopeRows(inv.Tokens[0].Scope); len(errs) > 0 || rows[0].TargetRange != "192.168.31.50" {
		t.Errorf("%+v %v", rows, errs)
	}
}

// A published port is reached through its name and through what is allowed on its machine, on that port alone.
func TestWhoCanReachAPublishedPort(t *testing.T) {
	inv := team()
	inv.Services = slices.Clone(inv.Services)
	inv.Services[slices.IndexFunc(inv.Services, func(s Service) bool { return s.ID == "sv-app" })].Port = 8080
	c := mustCompile(t, `{"allow_private_access": true, "rules": [
		{"src": ["user:ana@example.test"], "dst": ["service:runner/app"], "allow": ["private_access"]},
		{"src": ["user:bo@example.test"], "dst": ["machine:runner"], "allow": ["private_access"], "ports": [8080]},
		{"src": ["user:cy@example.test"], "dst": ["machine:runner"], "allow": ["private_access"], "ports": [5432]}]}`, inv)
	var who []string
	for _, a := range c.WhoCan(service("sv-app"), ActionPrivateAccess) {
		who = append(who, a.Subject)
	}
	if slices.Sort(who); !slices.Equal(who, []string{"user:ana@example.test", "user:bo@example.test"}) {
		t.Fatalf("who can reach the port: %v", who)
	}
}
