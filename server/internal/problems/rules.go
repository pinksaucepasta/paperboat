// Package problems finds what is wrong with this installation, tells the operators by mail and keeps the list the admin
// panel shows.
//
// This file is the rules: pure functions, no I/O. testdata/rules.json holds the cases they answer.
package problems

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Level says who hears of a problem and when: now is mailed once it has lasted, today goes into one morning mail, later is
// only on the page.
type Level string

const (
	Now   Level = "now"
	Today Level = "today"
	Later Level = "later"
)

// Rule is a level and how long something must last first (0: the check behind it already waited three minutes).
type Rule struct {
	Level Level
	After time.Duration
}

// Rules is the one table of alerts.
var Rules = map[string]Rule{
	"region_down":        {Now, 0},
	"machine_down":       {Now, 0},
	"database_disk_full": {Now, 3 * time.Minute},
	"backup":             {Now, 3 * time.Minute},
	"node_down":          {Today, 0},
	"report_stopped":     {Today, 0},
	"disk_high":          {Today, 3 * time.Minute},
	"files_high":         {Today, 3 * time.Minute},
	"ports_full":         {Now, 0},
	"ports_high":         {Today, 0},
	"deploy":             {Today, 0},
	"memory_high":        {Later, 10 * time.Minute},
	"cpu_high":           {Later, 10 * time.Minute},
	"queue":              {Later, 10 * time.Minute},
	"error_often":        {Today, 0},
	"error_new":          {Later, 0},
	"error_back":         {Later, 0},

	"certificate_expiring": {Today, 0},
	"certificate_expired":  {Now, 0},
	"storage_down":         {Now, 3 * time.Minute},
	"storage_high":         {Today, 3 * time.Minute},
	"update_available":     {Later, 0},
	"privacy_missing":      {Today, 0},
	"storage_missing":      {Today, 0},
	"storage_key_lost":     {Today, 0},
	"people_waiting":       {Later, 0}, // has its own mail (mailWaiting)
}

// Percent full, and the points it must fall below its line before the problem is over.
const (
	diskLine         = 80
	databaseDiskLine = 90
	filesLine        = 80
	memoryLine       = 90
	cpuLine          = 90
	portsLine        = 70
	portsFullLine    = 90
	margin           = 5
)

// How long a source may be quiet.
const (
	SilentMachine = 3 * time.Minute
	silentReport  = 12 * time.Minute // pbh reports every 5 minutes while nothing changes
	silentBackup  = 20 * time.Minute
)

// Mail times.
const (
	mailGap    = 10 * time.Minute // between two mails about things that are wrong now
	settle     = time.Minute      // things that start together make one mail: wait until nothing new has started for this long
	groupWait  = 3 * time.Minute  // and at most this long
	morningUTC = 150 * time.Minute
)

// A certificate is renewed when a third of its life is left. These are far past that.
const (
	certificateLife = 90 * 24 * time.Hour // when its start is not known
	expiringWithin  = 14 * 24 * time.Hour // or a quarter of its life, when that is less
	expiredWithin   = 3 * 24 * time.Hour  // or a tenth of its life
)

// Usage is percent of a machine's capacity. A nil value was not read.
type Usage struct {
	CPU, Memory, Files *int
	Storage            *int // of the file storage's share of the disk
	Disks              map[string]int
}

// Backup is the last look at the database's backups. Problems is {check: what is wrong}.
type Backup struct {
	At       time.Time
	Problems map[string]string
}

type Certificate struct {
	Name            string
	Issued, Expires time.Time
}

// Machine is one computer that runs a part of the installation, or a node Paperboat runs.
type Machine struct {
	ID, Name string
	// Host runs the server, database, console or admin panel: when it is gone, the installation is hurt at once.
	Host     bool
	Database bool
	// Answers is false only when the server looked from outside and nothing answered.
	Answers bool
	// Nodes are the edges and relays on it ("edge:id", "relay:id"): when they are down, that says it.
	Nodes        []string
	Seen         time.Time
	Usage        Usage
	Backup       *Backup
	Certificates []Certificate
}

// Node is an edge or relay for everyone, as the server hears from it.
type Node struct {
	ID, Name, Role, Region, RegionName string
	Down                               bool
	Since                              time.Time // the last thing heard
}

// Update is an update of a node that did not go through.
type Update struct {
	Node, Name string
	RolledBack bool
	Detail     string
	At         time.Time
}

// AvailableUpdate is a newer release reported by pbh when automatic updates are off.
type AvailableUpdate struct {
	Version string
}

// Waiting is how many people wait for approval, and when the newest made their account.
type Waiting struct {
	Count  int
	Newest time.Time
}

func (w Waiting) title() string {
	if w.Count == 1 {
		return "1 person waits for approval"
	}
	return strconv.Itoa(w.Count) + " people wait for approval"
}

// peopleWaiting is the key of their problem: one for all of them.
const peopleWaiting = "people:waiting"

// World is everything the rules look at.
type World struct {
	Now             time.Time
	Machines        []Machine
	Nodes           []Node
	Counts          map[string]int64 // stuck work, and "ports:<region>" in percent
	Updates         []Update
	AvailableUpdate *AvailableUpdate
	// NoPrivacy: this server sells plans, which needs a privacy policy, and nobody set its address.
	NoPrivacy bool
	// NoStorage: nobody set where files are stored, and pbh runs no storage beside the server.
	NoStorage bool
	// Plans: workspaces keep recordings and waiting files elsewhere, so only support files miss it.
	Plans bool
	// StorageKeyLost: the stored secret key can no longer be decrypted (ownstorage.ErrKeyLost).
	StorageKeyLost bool
	// Waiting are the people an admin has to let in (auth.StatusWaiting).
	Waiting Waiting
	// Storage is nil when this server has no file storage to check.
	Storage *bool // answers
	// Errors is what the error tracker said; nil when this server has none.
	Errors *ErrorLook
	// Open are the open problems and their level, for the recovery margin.
	Open map[string]Level
	// Disks is percent per day for each "machine:mount", for "full in about N days".
	Disks map[string]map[string]int
}

// Finding is one thing wrong right now.
type Finding struct {
	Key, Source, Title, Detail string
	Level                      Level
	After                      time.Duration
	Since                      time.Time // zero: now
	Renews                     bool      // a later Since replaces the kept one: something was added to the problem
}

// clip shortens s to at most limit characters: names and causes come from machines, and the panel's fields are bounded.
func clip(s string, limit int) string {
	n := 0
	for i := range s {
		if n == limit {
			return s[:i]
		}
		n++
	}
	return s
}

func finding(rule, key, source, title, detail string, since time.Time) Finding {
	r := Rules[rule]
	return Finding{Key: key, Source: source, Title: clip(title, 200), Detail: clip(detail, 1000), Level: r.Level, After: r.After, Since: since}
}

func plural(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + one + "s"
}

// daysLeft is the days until a disk is full at the pace of the last days; false when it is not filling up, or that is not
// known yet.
func daysLeft(days map[string]int, percent int) (int, bool) {
	if len(days) < 3 {
		return 0, false
	}
	known := slices.Sorted(maps.Keys(days))
	first, err := time.Parse(time.DateOnly, known[0])
	last, lastErr := time.Parse(time.DateOnly, known[len(known)-1])
	if err != nil || lastErr != nil || !last.After(first) {
		return 0, false
	}
	pace := float64(percent-days[known[0]]) / (last.Sub(first).Hours() / 24)
	if pace <= 0.05 {
		return 0, false
	}
	return max(1, int(math.Round(float64(100-percent)/pace))), true
}

func (w World) over(key string, percent, line int, open bool) bool {
	if open {
		line -= margin
	}
	return percent >= line
}

func (w World) isOpen(key string) bool { _, ok := w.Open[key]; return ok }

func usageFindings(w World, m Machine) []Finding {
	var out []Finding
	source := "machine:" + m.ID
	add := func(rule, key, title, detail string) {
		out = append(out, finding(rule, key, source, title, detail, time.Time{}))
	}
	for _, mount := range slices.Sorted(maps.Keys(m.Usage.Disks)) {
		percent, where, key := m.Usage.Disks[mount], "", "disk:"+m.ID+":"+mount
		if mount != "/" {
			where = " (" + mount + ")"
		}
		detail := "Machine."
		if left, ok := daysLeft(w.Disks[m.ID+":"+mount], percent); ok {
			detail += " Full in about " + plural(left, "day") + "."
		}
		title := fmt.Sprintf("%s disk%s is %d%% full", m.Name, where, percent)
		if m.Database && w.over(key, percent, databaseDiskLine, w.Open[key] == Now) {
			add("database_disk_full", key, title, detail)
		} else if w.over(key, percent, diskLine, w.isOpen(key)) {
			add("disk_high", key, title, detail)
		}
	}
	over := func(key string, percent *int, line int) bool {
		return percent != nil && w.over(key, *percent, line, w.isOpen(key))
	}
	if key := "files:" + m.ID; over(key, m.Usage.Files, filesLine) {
		add("files_high", key, fmt.Sprintf("%s has %d%% of its files open", m.Name, *m.Usage.Files), "Machine. At 100% nothing new can open a file or a connection.")
	}
	if key := "storage:" + m.ID; over(key, m.Usage.Storage, diskLine) {
		add("storage_high", key, fmt.Sprintf("File storage on %s is %d%% full", m.Name, *m.Usage.Storage), "Storage. At 100% it takes no new file or recording. It has a fixed share of the disk, so the database keeps its room.")
	}
	if key := "memory:" + m.ID; over(key, m.Usage.Memory, memoryLine) {
		add("memory_high", key, fmt.Sprintf("%s memory is over %d%%", m.Name, memoryLine-margin), "Machine.")
	}
	if key := "cpu:" + m.ID; over(key, m.Usage.CPU, cpuLine) {
		add("cpu_high", key, fmt.Sprintf("%s processor is over %d%%", m.Name, cpuLine-margin), "Machine.")
	}
	return out
}

func certificateFindings(w World, m Machine) []Finding {
	var out []Finding
	for _, c := range m.Certificates {
		life := certificateLife
		if !c.Issued.IsZero() && c.Expires.After(c.Issued) {
			life = c.Expires.Sub(c.Issued)
		}
		left := c.Expires.Sub(w.Now)
		if left > min(expiringWithin, life/4) {
			continue
		}
		rule, title := "certificate_expiring", fmt.Sprintf("The certificate of %s runs out in %s", c.Name, span(left))
		if left <= 0 {
			rule, title = "certificate_expired", "The certificate of "+c.Name+" has run out"
		} else if left <= min(expiredWithin, life/10) {
			rule = "certificate_expired"
		}
		out = append(out, finding(rule, "cert:"+m.ID+":"+c.Name, "machine:"+m.ID, title, "Certificate on "+m.Name+". It was not renewed.", time.Time{}))
	}
	return out
}

func span(d time.Duration) string {
	if d >= 48*time.Hour {
		return plural(int(d/(24*time.Hour)), "day")
	}
	return plural(max(1, int(d/time.Hour)), "hour")
}

var backupTitles = map[string]string{"backup_archiver": "The database change log is not archived", "backup_wal": "The database change log fills the disk", "backup_fresh": "Backups are failing"}

func backupFindings(w World, m Machine) []Finding {
	if m.Backup == nil {
		return nil
	}
	var out []Finding
	source := "machine:" + m.ID
	for _, check := range slices.Sorted(maps.Keys(m.Backup.Problems)) {
		title, ok := backupTitles[check]
		if !ok {
			title = "Backups have a problem"
		}
		out = append(out, finding("backup", "backup:"+check, source, title, "Backups. "+m.Backup.Problems[check]+".", time.Time{}))
	}
	if w.Now.Sub(m.Backup.At) > silentBackup {
		out = append(out, finding("report_stopped", "silent:backup", source, "The backup check stopped", "Backups. The database still reports.", m.Backup.At))
	}
	return out
}

func machineFindings(w World) []Finding {
	down := map[string]bool{}
	for _, n := range w.Nodes {
		down[n.ID] = n.Down
	}
	var out []Finding
	for _, m := range w.Machines {
		if w.Now.Sub(m.Seen) <= SilentMachine {
			out = append(out, usageFindings(w, m)...)
			out = append(out, certificateFindings(w, m)...)
			out = append(out, backupFindings(w, m)...)
			continue
		}
		key, source := "silent:"+m.ID, "machine:"+m.ID
		switch {
		case m.Host && !m.Answers:
			out = append(out, finding("machine_down", key, source, m.Name+" is not answering", "Machine. No report, and no answer from outside.", m.Seen))
		case m.Host:
			out = append(out, finding("report_stopped", key, source, m.Name+" stopped reporting", "Machine. What it runs still answers.", m.Seen))
		case !slices.ContainsFunc(m.Nodes, func(id string) bool { return down[id] }):
			out = append(out, finding("report_stopped", key, source, m.Name+" stopped reporting", "Machine. It still answers.", m.Seen))
		}
	}
	return out
}

var roleNames = map[string][2]string{"edge": {"Edge", "Edges"}, "relay": {"Relay", "Relays"}}

func nodeFindings(w World) []Finding {
	var out []Finding
	regions := map[string][]Node{}
	for _, n := range w.Nodes {
		regions[n.Region] = append(regions[n.Region], n)
	}
	for _, region := range slices.Sorted(maps.Keys(regions)) {
		nodes := regions[region]
		var dead []string
		var since time.Time
		for _, role := range []string{"edge", "relay"} {
			mine := slices.DeleteFunc(slices.Clone(nodes), func(n Node) bool { return n.Role != role })
			if len(mine) == 0 || slices.ContainsFunc(mine, func(n Node) bool { return !n.Down }) {
				continue
			}
			dead = append(dead, role)
			for _, n := range mine {
				if since.IsZero() || n.Since.Before(since) {
					since = n.Since
				}
			}
		}
		if len(dead) > 0 {
			what := roleNames[dead[0]][1]
			if len(dead) == 2 {
				what = "Edges and relays"
			}
			out = append(out, finding("region_down", "region:"+region, "nodes", what+" in "+nodes[0].RegionName+" are down", "Machine. They send the server nothing.", since))
		}
		for _, n := range nodes {
			if n.Down && !slices.Contains(dead, n.Role) {
				out = append(out, finding("node_down", "node:"+n.ID, "nodes", roleNames[n.Role][0]+" "+n.Name+" is not answering", "Machine. It sends the server nothing.", n.Since))
			}
		}
	}
	return out
}

var countNames = map[string][2]string{
	"stuck_operations":         {"operation is stuck", "operations are stuck"},
	"unsent_mail":              {"email could not be sent", "emails could not be sent"},
	"uncertain_billing":        {"billing change has an unknown outcome", "billing changes have an unknown outcome"},
	"dns_records_kept":         {"old certificate text stays in DNS beside a record Paperboat did not make", "old certificate texts stay in DNS beside records Paperboat did not make"},
	"nodes_near_traffic_limit": {"node is near its monthly traffic limit", "nodes are near their monthly traffic limit"},
}

func countFindings(w World) []Finding {
	var out []Finding
	for _, name := range slices.Sorted(maps.Keys(w.Counts)) {
		n, key := w.Counts[name], "count:"+name
		if words, ok := countNames[name]; ok && n > 0 {
			word := words[1]
			if n == 1 {
				word = words[0]
			}
			out = append(out, finding("queue", key, "server", fmt.Sprintf("%d %s", n, word), "Server.", time.Time{}))
		}
		region, ok := strings.CutPrefix(name, "ports:")
		if !ok || !w.over(key, int(n), portsLine, w.isOpen(key)) {
			continue
		}
		label := region
		if i := slices.IndexFunc(w.Nodes, func(node Node) bool { return node.Region == region }); i >= 0 {
			label = w.Nodes[i].RegionName
		}
		rule := "ports_high"
		if w.over(key, int(n), portsFullLine, w.Open[key] == Now) {
			rule = "ports_full"
		}
		out = append(out, finding(rule, key, "server", fmt.Sprintf("%s has %d%% of its public port numbers in use", label, n),
			"Server. At 100% no new TCP or UDP tunnel can get a number there. Adding edges takes days.", time.Time{}))
	}
	return out
}

// Findings is everything wrong right now.
func Findings(w World) []Finding {
	out := append(nodeFindings(w), machineFindings(w)...)
	out = append(out, countFindings(w)...)
	for _, u := range w.Updates {
		title, detail := "An update of "+u.Name+" failed", "Updates."
		if u.RolledBack {
			title, detail = "An update of "+u.Name+" was rolled back", "Updates. The previous version runs again."
		}
		if u.Detail != "" {
			detail += " Cause: " + u.Detail
		}
		out = append(out, finding("deploy", "update:"+u.Node, "updates", title, detail, u.At))
	}
	if w.Storage != nil && !*w.Storage {
		out = append(out, finding("storage_down", "storage", "storage", "File storage does not answer", "Storage. The server cannot reach it.", time.Time{}))
	}
	if w.NoStorage {
		missing := "Recordings, waiting files and support files"
		if w.Plans {
			missing = "Support files"
		}
		out = append(out, finding("storage_missing", "storage:none", "storage", "There is no file storage", "Settings, Server. "+missing+" have no place to go.", time.Time{}))
	}
	if w.StorageKeyLost {
		out = append(out, finding("storage_key_lost", "storage:key", "storage", "The file storage needs its secret key again", "Settings, Server. The saved key can no longer be read, so no file is stored or opened.", time.Time{}))
	}
	if w.Waiting.Count > 0 {
		out = append(out, finding("people_waiting", peopleWaiting, "users", w.Waiting.title(), "Users. Approve or decline them.", time.Time{}))
	}
	if w.NoPrivacy {
		out = append(out, finding("privacy_missing", "links:privacy", "links", "The privacy policy has no address", "Settings, Server. A server that sells plans must link one.", time.Time{}))
	}
	if w.AvailableUpdate != nil && w.AvailableUpdate.Version != "" {
		out = append(out, finding("update_available", "update:available", "updates",
			"Version "+w.AvailableUpdate.Version+" is available",
			"Updates. Automatic updates are off. Open Settings, Updates to install it.", time.Time{}))
	}
	return append(out, errorFindings(w)...)
}

// Mailed says what mail a problem has been in.
const (
	mailedNo      = 0
	mailedMorning = 1
	mailedNow     = 2
)

// Problem is a finding that is kept: open until it goes away, shown once it has lasted long enough.
type Problem struct {
	ID, Key, Source, Title, Detail string
	Level                          Level
	Since                          time.Time
	Ended, MutedUntil              *time.Time
	Shown                          bool
	Mailed                         int
}

func (p Problem) muted(now time.Time) bool { return p.MutedUntil != nil && p.MutedUntil.After(now) }

// Step is what changes in the problem list.
type Step struct{ Insert, Update, End, Drop []Problem }

// held reports whether a source that went quiet keeps its problem: it says nothing about it until it reports again.
func held(p Problem, w World) bool {
	if strings.HasPrefix(p.Key, "silent:") {
		return false
	}
	if p.Source == "errors" {
		return w.Errors != nil && w.Now.Sub(w.Errors.Seen) > silentErrors
	}
	id, ok := strings.CutPrefix(p.Source, "machine:")
	if !ok {
		return false
	}
	i := slices.IndexFunc(w.Machines, func(m Machine) bool { return m.ID == id })
	return i >= 0 && w.Now.Sub(w.Machines[i].Seen) > SilentMachine
}

// Advance compares the open problems with what is found now. A finding that has not lasted long enough is kept but not
// shown; if it goes away first, it never was a problem.
func Advance(open []Problem, found []Finding, w World) Step {
	var step Step
	byKey := map[string]Problem{}
	for _, p := range open {
		byKey[p.Key] = p
	}
	seen := map[string]bool{}
	for _, f := range found {
		if seen[f.Key] { // two database machines, or a certificate named twice: one open problem a key
			continue
		}
		seen[f.Key] = true
		p, known := byKey[f.Key]
		delete(byKey, f.Key)
		next := p
		if !known {
			next.Since = w.Now
			if !f.Since.IsZero() && f.Since.Before(w.Now) {
				next.Since = f.Since
			}
		}
		// The database keeps microseconds.
		if since := f.Since.Truncate(time.Microsecond); f.Renews && since.After(next.Since) {
			next.Since = since
		}
		next.Key, next.Source, next.Title, next.Detail, next.Level = f.Key, f.Source, f.Title, f.Detail, f.Level
		next.Shown = p.Shown || w.Now.Sub(next.Since) >= f.After
		switch {
		case !known:
			step.Insert = append(step.Insert, next)
		case p.Title != next.Title || p.Detail != next.Detail || p.Level != next.Level || p.Shown != next.Shown || !p.Since.Equal(next.Since):
			step.Update = append(step.Update, next)
		}
	}
	for _, p := range slices.SortedFunc(maps.Values(byKey), func(a, b Problem) int { return cmp.Compare(a.Key, b.Key) }) {
		switch {
		case held(p, w):
		case p.Shown:
			step.End = append(step.End, p)
		default:
			step.Drop = append(step.Drop, p)
		}
	}
	return step
}

// dueNow are the problems to mail now; none when there are none or it is not time yet.
func dueNow(open []Problem, lastMail, now time.Time) []Problem {
	var due []Problem
	var first, last time.Time
	all := true
	for _, p := range open {
		if p.Level != Now || p.Mailed >= mailedNow || p.muted(now) {
			continue
		}
		if first.IsZero() || p.Since.Before(first) {
			first = p.Since
		}
		if p.Since.After(last) {
			last = p.Since
		}
		if p.Shown {
			due = append(due, p)
		} else {
			all = false
		}
	}
	if len(due) == 0 || now.Sub(lastMail) < mailGap {
		return nil
	}
	if all && now.Sub(last) >= settle || now.Sub(first) >= groupWait {
		return due
	}
	return nil
}

// dueMorning is the morning mail: what is new since the last one, with whatever urgent thing is still open; none when
// nothing new is open.
func dueMorning(open []Problem, now time.Time) []Problem {
	var list []Problem
	fresh := false
	for _, p := range open {
		if !p.Shown || p.muted(now) || p.Level == Later {
			continue
		}
		list = append(list, p)
		fresh = fresh || p.Level == Today && p.Mailed == mailedNo
	}
	if !fresh {
		return nil
	}
	return list
}

func morningOf(now time.Time) string { return now.Add(-morningUTC).UTC().Format(time.DateOnly) }
