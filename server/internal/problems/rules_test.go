package problems

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

var testNow = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

type caseMachine struct {
	ID, Name       string
	Host, Database bool
	Answers        *bool
	Nodes          []string
	Age            int
	Usage          struct {
		CPU, Memory, Files *int
		Disks              map[string]int
	}
	Backup *struct {
		Age      int
		Problems map[string]string
	}
}

type caseNode struct {
	ID, Role, Region string
	RegionName       string `json:"region_name"`
	Down             bool
	Age              int
}

type caseProblem struct {
	Key, Machine string
	Level        Level
	Shown        *bool
	SinceAge     int `json:"since_age"`
	Mailed       int
	Muted        bool
}

type ruleCases struct {
	Findings []struct {
		Name     string
		Machines []caseMachine
		Nodes    []caseNode
		Counts   map[string]int64
		Open     map[string]Level
		Disks    map[string]map[string]int
		Expect   []string
		Details  map[string]string
	}
	DaysLeft [][3]json.RawMessage `json:"days_left"`
	Advance  []struct {
		Name     string
		Machines []caseMachine
		Open     []caseProblem
		Expect   map[string][]string
	}
	DueNow []struct {
		Name        string
		Problems    []caseProblem
		LastMailAge *int `json:"last_mail_age"`
		Expect      []int
	} `json:"due_now"`
	DueMorning []struct {
		Name     string
		Problems []caseProblem
		Expect   []int
	} `json:"due_morning"`
	MorningOf [][2]string `json:"morning_of"`
}

func readCases(t *testing.T) ruleCases {
	t.Helper()
	raw, err := os.ReadFile("testdata/rules.json")
	if err != nil {
		t.Fatal(err)
	}
	var out ruleCases
	if err = json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func ago(seconds int) time.Time { return testNow.Add(-time.Duration(seconds) * time.Second) }

func caseWorld(machines []caseMachine, nodes []caseNode) World {
	w := World{Now: testNow}
	for _, m := range machines {
		machine := Machine{ID: m.ID, Name: m.Name, Host: m.Host, Database: m.Database, Answers: m.Answers == nil || *m.Answers, Nodes: m.Nodes, Seen: ago(m.Age),
			Usage: Usage{CPU: m.Usage.CPU, Memory: m.Usage.Memory, Files: m.Usage.Files, Disks: m.Usage.Disks}}
		if m.Backup != nil {
			machine.Backup = &Backup{At: ago(m.Backup.Age), Problems: m.Backup.Problems}
		}
		w.Machines = append(w.Machines, machine)
	}
	for _, n := range nodes {
		w.Nodes = append(w.Nodes, Node{ID: n.Role + ":" + n.ID, Name: n.ID, Role: n.Role, Region: n.Region, RegionName: n.RegionName, Down: n.Down, Since: ago(n.Age)})
	}
	return w
}

func caseProblems(in []caseProblem) []Problem {
	out := []Problem{}
	for i, c := range in {
		p := Problem{ID: string(rune('a' + i)), Key: c.Key, Source: "machine:" + c.Machine, Title: "t", Detail: "d", Level: c.Level, Since: ago(c.SinceAge), Shown: c.Shown == nil || *c.Shown, Mailed: c.Mailed}
		if p.Level == "" {
			p.Level = Now
		}
		if c.Muted {
			until := testNow.Add(time.Hour)
			p.MutedUntil = &until
		}
		out = append(out, p)
	}
	return out
}

func TestRuleFindings(t *testing.T) {
	for _, c := range readCases(t).Findings {
		w := caseWorld(c.Machines, c.Nodes)
		w.Counts, w.Open, w.Disks = c.Counts, c.Open, c.Disks
		got := []string{}
		details := map[string]string{}
		for _, f := range Findings(w) {
			got = append(got, string(f.Level)+" "+f.Key+": "+f.Title)
			details[f.Key] = f.Detail
		}
		slices.Sort(got)
		slices.Sort(c.Expect)
		if !slices.Equal(got, c.Expect) {
			t.Errorf("%s:\n got  %q\n want %q", c.Name, got, c.Expect)
		}
		for key, want := range c.Details {
			if details[key] != want {
				t.Errorf("%s: detail of %s is %q, want %q", c.Name, key, details[key], want)
			}
		}
	}
}

func TestProblemLife(t *testing.T) {
	cases := readCases(t)
	for _, c := range cases.DaysLeft {
		var days map[string]int
		var percent int
		var want *int
		if err := json.Unmarshal(c[0], &days); err != nil {
			t.Fatal(err)
		}
		_ = json.Unmarshal(c[1], &percent)
		_ = json.Unmarshal(c[2], &want)
		got, ok := daysLeft(days, percent)
		if ok != (want != nil) || ok && got != *want {
			t.Errorf("daysLeft(%v, %d) = %d %v", days, percent, got, ok)
		}
	}
	for _, c := range cases.Advance {
		w := caseWorld(c.Machines, nil)
		step := Advance(caseProblems(c.Open), Findings(w), w)
		for name, list := range map[string][]Problem{"insert": step.Insert, "update": step.Update, "end": step.End, "drop": step.Drop} {
			got := []string{}
			for _, p := range list {
				shown := " waiting"
				if p.Shown {
					shown = " shown"
				}
				got = append(got, p.Key+shown)
			}
			if !slices.Equal(got, append([]string{}, c.Expect[name]...)) {
				t.Errorf("%s: %s = %q, want %q", c.Name, name, got, c.Expect[name])
			}
		}
	}
	indexes := func(all, chosen []Problem) []int {
		out := []int{}
		for _, p := range chosen {
			out = append(out, slices.IndexFunc(all, func(a Problem) bool { return a.ID == p.ID }))
		}
		return out
	}
	for _, c := range cases.DueNow {
		problems, last := caseProblems(c.Problems), time.Time{}
		if c.LastMailAge != nil {
			last = ago(*c.LastMailAge)
		}
		if got := indexes(problems, dueNow(problems, last, testNow)); !slices.Equal(got, c.Expect) {
			t.Errorf("due now, %s: %v, want %v", c.Name, got, c.Expect)
		}
	}
	for _, c := range cases.DueMorning {
		problems := caseProblems(c.Problems)
		if got := indexes(problems, dueMorning(problems, testNow)); !slices.Equal(got, c.Expect) {
			t.Errorf("due in the morning, %s: %v, want %v", c.Name, got, c.Expect)
		}
	}
	for _, c := range cases.MorningOf {
		at, err := time.Parse(time.RFC3339, c[0])
		if err != nil || morningOf(at) != c[1] {
			t.Errorf("morningOf(%s) = %s, want %s", c[0], morningOf(at), c[1])
		}
	}
}

// Certificates, file storage and the updates of nodes.
func TestAMachineIsHeardWhileItAsksForWork(t *testing.T) {
	at := func(age time.Duration) *time.Time { t := testNow.Add(-age); return &t }
	for name, c := range map[string]struct {
		machine stored
		silent  bool
	}{
		"nothing changed, still asks":   {stored{LastReport: at(5 * time.Minute), Asked: at(time.Minute)}, false},
		"gone":                          {stored{LastReport: at(4 * time.Minute), Asked: at(4 * time.Minute)}, true},
		"asks but reports no more":      {stored{LastReport: at(20 * time.Minute), Asked: at(time.Second)}, true},
		"has only just joined":          {stored{Joined: *at(time.Minute)}, false},
		"joined and never said a thing": {stored{Joined: *at(time.Hour), Asked: at(time.Second)}, true},
	} {
		if got := testNow.Sub(c.machine.seen()) > SilentMachine; got != c.silent {
			t.Errorf("%s: silent is %t", name, got)
		}
	}
}

func TestCertificateStorageAndUpdateFindings(t *testing.T) {
	day := 24 * time.Hour
	certificate := func(name string, left, life time.Duration) Certificate {
		return Certificate{Name: name, Expires: testNow.Add(left), Issued: testNow.Add(left - life)}
	}
	down := false
	w := World{Now: testNow, Storage: &down, Machines: []Machine{{ID: "m", Name: "box-1", Seen: testNow, Certificates: []Certificate{
		certificate("fine.example.test", 30*day, 90*day), certificate("week.example.test", 14*day, 90*day), certificate("late.example.test", 3*day, 90*day),
		certificate("gone.example.test", -time.Hour, 90*day), certificate("short-fine.example.test", 4*time.Hour, 12*time.Hour), certificate("short.example.test", 2*time.Hour, 12*time.Hour),
	}}}, Updates: []Update{{Node: "n", Name: "Home", RolledBack: true, Detail: "no room", At: testNow}}}
	got := []string{}
	for _, f := range Findings(w) {
		got = append(got, string(f.Level)+" "+f.Title)
	}
	for _, c := range []struct {
		percent int
		open    map[string]Level
		want    int
	}{{79, nil, 0}, {80, nil, 1}, {76, map[string]Level{"storage:m": Today}, 1}, {74, map[string]Level{"storage:m": Today}, 0}} {
		full := Findings(World{Now: testNow, Open: c.open, Machines: []Machine{{ID: "m", Name: "box-1", Seen: testNow, Usage: Usage{Storage: &c.percent}}}})
		if len(full) != c.want || c.want == 1 && (full[0].Key != "storage:m" || full[0].Level != Today) {
			t.Errorf("file storage at %d%%, open %v: %+v", c.percent, c.open, full)
		}
	}
	twice := Machine{ID: "m", Name: "box-1", Seen: testNow, Certificates: []Certificate{certificate("x.example.test", day, 90*day), certificate("x.example.test", day, 90*day)}}
	if step := Advance(nil, Findings(World{Now: testNow, Machines: []Machine{twice}}), World{Now: testNow}); len(step.Insert) != 1 {
		t.Errorf("one key twice makes %d problems", len(step.Insert))
	}
	want := []string{
		"today The certificate of week.example.test runs out in 14 days",
		"now The certificate of late.example.test runs out in 3 days",
		"now The certificate of gone.example.test has run out",
		"today The certificate of short.example.test runs out in 2 hours",
		"today An update of Home was rolled back",
		"now File storage does not answer",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

func TestAServerWithoutFileStorageSaysSo(t *testing.T) {
	if out := Findings(World{Now: testNow, NoStorage: true}); len(out) != 1 || out[0].Key != "storage:none" || out[0].Level != Today {
		t.Fatalf("findings = %+v", out)
	}
	if out := Findings(World{Now: testNow, StorageKeyLost: true}); len(out) != 1 || out[0].Key != "storage:key" || out[0].Level != Today {
		t.Fatalf("findings = %+v", out)
	}
}

func TestOnAServerWithPlansOnlySupportFilesMissTheStorage(t *testing.T) {
	if out := Findings(World{Now: testNow, NoStorage: true, Plans: true}); len(out) != 1 || strings.Contains(out[0].Detail, "ecordings") || !strings.Contains(out[0].Detail, "Support files have") {
		t.Fatalf("findings = %+v", out)
	}
}

func TestAServerWithPlansSaysThatItsPrivacyPolicyIsMissing(t *testing.T) {
	if out := Findings(World{Now: testNow, NoPrivacy: true}); len(out) != 1 || out[0].Key != "links:privacy" || out[0].Level != Today {
		t.Fatalf("findings = %+v", out)
	}
}

func TestPeopleWhoWaitAreOneProblem(t *testing.T) {
	for n, title := range map[int]string{1: "1 person waits for approval", 7: "7 people wait for approval"} {
		out := Findings(World{Now: testNow, Waiting: Waiting{Count: n, Newest: testNow}})
		if len(out) != 1 || out[0].Key != peopleWaiting || out[0].Title != title || out[0].Level != Later {
			t.Fatalf("findings = %+v", out)
		}
	}
}
