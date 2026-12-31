package session

import (
	"encoding/base64"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

// A program says what it does with OSC 7501 (https://www.superlogical.com/rex/docs/build/program-status, revision 0.4).
// Programs that do not know it yet are read from the older signals: a notification (OSC 9, 777, 99) is "needs you" until
// a person looks, and progress (OSC 9;4) is "working" or "failed" until the program takes it back or ends. The host reads
// them once, for every viewer. All of it is untrusted text.
const (
	maxStatusSequence = 4096 // ESC ] to its terminator
	maxStatusRecords  = 256
	maxStatusMessage  = 256 // characters shown of a message
	// longWork is how long a program must have worked for its end to be worth a notice.
	longWork = time.Minute
	// noticeGap is the least time between two notices of one terminal.
	noticeGap = 30 * time.Second
	// typedRecently: whoever typed this short ago in a window that does not say whether it is visible (pb in a local
	// terminal) is taken to be there still.
	typedRecently = 2 * time.Minute
	// maxStatusAnswers bounds the answers to one read of output.
	maxStatusAnswers = 16

	statusAnswer = "\x1b]7501;?:states=idle,working,done,blocked,error:kinds=permission,question,auth\x1b\\"
	// olderSignal is the record of a program without OSC 7501; no reported id contains a space.
	olderSignal = "older signal"
)

var (
	statusKey   = regexp.MustCompile(`^[a-z]+$`)
	statusValue = regexp.MustCompile(`^[A-Za-z0-9_.,+/=-]*$`)
	statusID    = regexp.MustCompile(`^[A-Za-z0-9_.+-]{1,32}(?:/[A-Za-z0-9_.+-]{1,32}){0,7}$`)
	statusApp   = regexp.MustCompile(`^[A-Za-z0-9_.+-]{1,32}$`)
)

type statusRecord struct {
	terminaldetails.Status // State as shown to people; "" is idle
	at                     time.Time
	order                  uint64
	workingSince           time.Time     // zero unless it works, or is blocked while it does
	worked                 time.Duration // before it was done or failed
	seen                   bool          // a person has looked since
	once                   bool          // a notification: looking at it answers it
	group                  int           // the process group that was in the foreground, 0 when unknown
}

// programStatus is what the programs of one terminal say about themselves.
type programStatus struct {
	records map[string]statusRecord
	order   uint64
	speaks  bool // the running program uses OSC 7501: its older signals are not read
	speaker int  // that program's process group, 0 when it is the shell or unknown
	asked   int  // unanswered "?" queries
	// foreground is the terminal's foreground process group, 0 when that is the shell or unknown.
	foreground func() int
	ended      func(group int) bool // whether nothing of the process group is left
	// notice is what the owner is to be told, noticedAt when the last one was raised.
	notice    string
	noticedAt time.Time
	pending   struct{ id, title, body string } // an unfinished OSC 99
}

// osc reads one complete sequence.
func (p *programStatus) osc(code, value string, now time.Time) {
	switch code {
	case "7501":
		if len(code)+len(value)+5 > maxStatusSequence { // with ESC ], the semicolon and the longer end, ESC and a backslash
			return
		}
		if value == "?" {
			p.asked = min(p.asked+1, maxStatusAnswers)
			return
		}
		p.report(value, now)
	case "133":
		if value == "A" || strings.HasPrefix(value, "A;") { // a new prompt
			p.programEnded()
		}
	case "9":
		p.osc9(value, now)
	case "777":
		if rest, ok := strings.CutPrefix(value, "notify;"); ok {
			title, body, _ := strings.Cut(rest, ";")
			p.notification(title, body, now)
		}
	case "99":
		p.osc99(value, now)
	}
}

func (p *programStatus) report(value string, now time.Time) {
	keys := map[string]string{}
	for pair := range strings.SplitSeq(value, ":") {
		key, one, ok := strings.Cut(pair, "=")
		key, one = strings.TrimSpace(key), strings.TrimSpace(one)
		if !ok || !statusKey.MatchString(key) || !statusValue.MatchString(one) {
			continue
		}
		if len(key) > 16 {
			return
		}
		keys[key] = one
	}
	id, named := keys["id"]
	if named && (len(id) > 128 || !statusID.MatchString(id)) {
		return
	}
	title, okTitle := statusText(keys["title"], 192)
	message, okMessage := statusText(keys["msg"], 2048)
	if !okTitle || !okMessage {
		return
	}
	record := statusRecord{}
	switch keys["state"] {
	case "clear":
		p.speaks = named
		for other := range p.records {
			if !named || other == id || strings.HasPrefix(other, id+"/") {
				delete(p.records, other)
			}
		}
		delete(p.records, olderSignal)
		return
	case "idle":
	case "working":
		record.State = terminaldetails.StatusWorking
	case "done":
		record.State = terminaldetails.StatusDone
	case "error":
		record.State = terminaldetails.StatusFailed
	case "blocked":
		record.State = terminaldetails.StatusNeedsYou
		if kind := keys["kind"]; kind == "permission" || kind == "question" || kind == "auth" {
			record.Kind = kind
		}
	default:
		return
	}
	if statusApp.MatchString(keys["app"]) {
		record.App = keys["app"]
	}
	record.Message = joined(title, message)
	p.speaks = true
	if p.foreground != nil {
		p.speaker = p.foreground()
	}
	delete(p.records, olderSignal)
	p.set(id, record, now)
}

// statusText is a title or message: base64 of one line of UTF-8, at most maximum bytes long. Direction and other
// invisible characters are taken out; a control character refuses the report.
func statusText(encoded string, maximum int) (string, bool) {
	if len(encoded) > (maximum+2)/3*4 {
		return "", false
	}
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(encoded, "="))
	if err != nil || len(raw) > maximum || !utf8.Valid(raw) || strings.IndexFunc(string(raw), unicode.IsControl) >= 0 {
		return "", false
	}
	return cleanIdentification(string(raw), maximum), true
}

func joined(title, message string) string {
	if title != "" && message != "" {
		title += ": "
	}
	return cleanIdentification(title+message, maxStatusMessage)
}

// set replaces the record of id. The same report again changes nothing a person has seen.
func (p *programStatus) set(id string, record statusRecord, now time.Time) {
	before, known := p.records[id]
	record.at = now
	switch record.State {
	case terminaldetails.StatusWorking, terminaldetails.StatusNeedsYou:
		if record.workingSince = before.workingSince; record.workingSince.IsZero() {
			record.workingSince = now
		}
		if p.foreground != nil && !record.once {
			record.group = p.foreground()
		}
	case terminaldetails.StatusDone, terminaldetails.StatusFailed:
		if !before.workingSince.IsZero() {
			record.worked = now.Sub(before.workingSince)
		}
	}
	if known && before.Status == record.Status && before.once == record.once {
		record.at, record.seen = before.at, before.seen
		record.worked = max(record.worked, before.worked)
	}
	if !known && len(p.records) >= maxStatusRecords {
		oldest, found := "", false
		for other, one := range p.records {
			if !found || one.order < p.records[oldest].order {
				oldest, found = other, true
			}
		}
		delete(p.records, oldest)
	}
	if p.records == nil {
		p.records = map[string]statusRecord{}
	}
	p.order++
	record.order = p.order
	p.records[id] = record
}

func (p *programStatus) osc9(value string, now time.Time) {
	number, rest, _ := strings.Cut(value, ";")
	if number == "" || strings.Trim(number, "0123456789") != "" {
		p.notification("", value, now)
		return
	}
	if number != "4" || !p.readsOlder() { // the other numbers are ConEmu's: a sleep, the folder and so on
		return
	}
	switch state, _, _ := strings.Cut(rest, ";"); state {
	case "0":
		if !p.records[olderSignal].once {
			delete(p.records, olderSignal)
		}
	case "1", "3": // with and without a percentage
		p.set(olderSignal, statusRecord{Status: terminaldetails.Status{State: terminaldetails.StatusWorking}}, now)
	case "2":
		p.set(olderSignal, statusRecord{Status: terminaldetails.Status{State: terminaldetails.StatusFailed}}, now)
	}
}

// osc99 reads kitty's notification: its title and body, which may come in parts, up to the one that ends it.
func (p *programStatus) osc99(value string, now time.Time) {
	metadata, payload, _ := strings.Cut(value, ";")
	id, part, encoded, done := "", "title", false, true
	for pair := range strings.SplitSeq(metadata, ":") {
		key, one, _ := strings.Cut(pair, "=")
		switch key {
		case "i":
			id = one
		case "p":
			part = one
		case "e":
			encoded = one == "1"
		case "d":
			done = one != "0"
		}
	}
	if part != "title" && part != "body" { // buttons, icons, close and support queries
		return
	}
	if encoded {
		raw, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(payload, "="))
		if err != nil || !utf8.Valid(raw) {
			return
		}
		payload = string(raw)
	}
	if p.pending.id != id {
		p.pending.title, p.pending.body = "", ""
	}
	p.pending.id = id
	if part == "title" {
		p.pending.title = cleanIdentification(p.pending.title+payload, maxStatusMessage)
	} else {
		p.pending.body = cleanIdentification(p.pending.body+payload, maxStatusMessage)
	}
	if done {
		title, body := p.pending.title, p.pending.body
		p.pending.id, p.pending.title, p.pending.body = "", "", ""
		p.notification(title, body, now)
	}
}

func (p *programStatus) notification(title, body string, now time.Time) {
	message := joined(cleanIdentification(title, maxStatusMessage), body)
	if message == "" || !p.readsOlder() {
		return
	}
	// Each is news, also one that says the same as the last.
	delete(p.records, olderSignal)
	p.set(olderSignal, statusRecord{Status: terminaldetails.Status{State: terminaldetails.StatusNeedsYou, Message: message}, once: true}, now)
}

// programEnded drops what is only true while a program runs; what it finished stays until a person looks.
func (p *programStatus) programEnded() {
	p.speaks = false
	for id, record := range p.records {
		if record.State != terminaldetails.StatusDone && record.State != terminaldetails.StatusFailed && !record.once {
			delete(p.records, id)
		}
	}
}

// reset is the terminal's full reset (RIS).
func (p *programStatus) reset() {
	p.records, p.speaks = nil, false
	p.pending.id, p.pending.title, p.pending.body = "", "", ""
}

// lookedAt is what a person's eyes settle: typedAt is when they last typed, looking whether they see it now.
func (p *programStatus) lookedAt(looking bool, typedAt time.Time) {
	for id, record := range p.records {
		if !looking && !typedAt.After(record.at) {
			continue
		}
		if record.once || record.State == terminaldetails.StatusDone || record.State == terminaldetails.StatusFailed {
			delete(p.records, id)
			continue
		}
		record.seen = true
		p.records[id] = record
	}
}

// readsOlder is whether an older signal counts: not while a program that uses OSC 7501 runs.
func (p *programStatus) readsOlder() bool {
	p.endGroups()
	if p.speaker == 0 && p.foreground != nil && p.foreground() != 0 { // the shell said it, or a program already gone
		p.speaks = false
	}
	return !p.speaks
}

// endGroups drops the records whose process group is gone: the program ended without a word.
func (p *programStatus) endGroups() {
	if p.ended == nil {
		return
	}
	running := 0
	for id, record := range p.records {
		switch {
		case record.group == 0:
		case p.ended(record.group):
			delete(p.records, id)
		case id != olderSignal:
			running = record.group
		}
	}
	if p.speaks && p.speaker != 0 && p.ended(p.speaker) {
		p.speaks, p.speaker = running != 0, running
	}
}

var statusRank = map[string]int{terminaldetails.StatusDone: 1, terminaldetails.StatusWorking: 2, terminaldetails.StatusFailed: 3, terminaldetails.StatusNeedsYou: 4}

// shown is the terminal's one status, nil when its programs say nothing: what needs a person comes first, then what
// works, then what is done; of equals the latest.
func (p *programStatus) shown() *terminaldetails.Status {
	var best statusRecord
	var at string
	for id, record := range p.records {
		rank, top := statusRank[record.State], statusRank[best.State]
		if rank > top || rank == top && rank > 0 && record.order > best.order {
			best, at = record, id
		}
	}
	if best.State == "" {
		return nil
	}
	out := best.Status
	for out.App == "" && at != "" && at != olderSignal { // a part belongs to the program above it
		at = at[:max(strings.LastIndexByte(at, '/'), 0)]
		out.App = p.records[at].App
	}
	return &out
}

// noticeAt is what the owner's phone is to be told now, "" for nothing: that a program needs them, or that long work is
// over. One they have seen is not told, one while they sit at the terminal waits (present), and two are noticeGap apart.
func (p *programStatus) noticeAt(now time.Time, present bool) string {
	wanted := ""
	for _, record := range p.records {
		switch {
		case record.seen:
		case record.State == terminaldetails.StatusNeedsYou:
			wanted = terminaldetails.StatusNeedsYou
		case (record.State == terminaldetails.StatusDone || record.State == terminaldetails.StatusFailed) && record.worked >= longWork && wanted == "":
			wanted = terminaldetails.StatusDone
		}
	}
	if wanted == p.notice {
		return wanted
	}
	if wanted != "" && (present || now.Sub(p.noticedAt) < noticeGap) {
		p.notice = ""
		return ""
	}
	if wanted != "" {
		p.noticedAt = now
	}
	p.notice = wanted
	return wanted
}

// takeAnswers is the host's answer to the queries since the last call.
func (p *programStatus) takeAnswers() string {
	answers := strings.Repeat(statusAnswer, p.asked)
	p.asked = 0
	return answers
}
