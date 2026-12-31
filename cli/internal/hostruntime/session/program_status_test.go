package session

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

func b64(text string) string { return base64.StdEncoding.EncodeToString([]byte(text)) }

// shownAs is what a terminal shows after this output: "state kind app message".
func shownAs(output string) string {
	var tracker identificationTracker
	tracker.Consume([]byte(output))
	return describe(&tracker.status)
}

func describe(p *programStatus) string {
	s := p.shown()
	if s == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprintf("%s|%s|%s|%s", s.State, s.Kind, s.App, s.Message))
}

func osc(body string) string { return "\x1b]" + body + "\x07" }

func TestProgramStatusFollowsTheSpec(t *testing.T) {
	working := osc("7501;state=working:app=claude-code")
	for name, test := range map[string]struct{ output, want string }{
		"working":                            {working, "working||claude-code|"},
		"ended by ST":                        {"\x1b]7501;state=working\x1b\\", "working|||"},
		"blocked with kind and message":      {osc("7501;state=blocked:kind=permission:app=pi:msg=" + b64("Run tests?")), "needs_you|permission|pi|Run tests?"},
		"title before message":               {osc("7501;state=done:title=" + b64("build") + ":msg=" + b64("ok")), "done|||build: ok"},
		"base64 without padding":             {osc("7501;state=done:msg=" + strings.TrimRight(b64("ok"), "=")), "done|||ok"},
		"unknown kind is absent":             {osc("7501;state=blocked:kind=coffee"), "needs_you|||"},
		"kind only when blocked":             {osc("7501;state=working:kind=auth"), "working|||"},
		"error":                              {osc("7501;state=error"), "failed|||"},
		"idle shows nothing":                 {working + osc("7501;state=idle"), ""},
		"unknown state is ignored":           {working + osc("7501;state=sleeping"), "working||claude-code|"},
		"no state is ignored":                {working + osc("7501;msg="+b64("x")), "working||claude-code|"},
		"bad pairs and unknown keys skipped": {osc("7501;nonsense:=x:X=1:color=red:state=done:msg=a b"), "done|||"},
		"the last repeat counts":             {osc("7501;state=done:state=working"), "working|||"},
		"a report replaces its record":       {osc("7501;state=done:msg="+b64("x")) + osc("7501;state=done"), "done|||"},
		"bad id is ignored":                  {osc("7501;state=done:id=a//b"), ""},
		"empty id is ignored":                {osc("7501;state=done:id="), ""},
		"nine levels are too many":           {osc("7501;state=done:id=a/b/c/d/e/f/g/h/i"), ""},
		"bad base64 refuses all":             {osc("7501;state=done:msg=%%%:msg=a=b"), ""},
		"a control character refuses all":    {osc("7501;state=done:msg=" + b64("a\x1b[31mb")), ""},
		"a line break refuses all":           {osc("7501;state=done:msg=" + b64("a\nb")), ""},
		"a C1 character refuses all":         {osc("7501;state=done:msg=" + b64("a\u009bb")), ""},
		"broken UTF-8 refuses all":           {osc("7501;state=done:msg=" + b64("a\xff")), ""},
		"direction characters are taken out": {osc("7501;state=done:msg=" + b64("a\u202eb\u2066c")), "done|||abc"},
		"a long title refuses all":           {osc("7501;state=done:title=" + b64(strings.Repeat("a", 193))), ""},
		"a long message is cut for show":     {osc("7501;state=done:msg=" + b64(strings.Repeat("a", 2048))), "done|||" + strings.Repeat("a", maxStatusMessage)},
		"a longer message refuses all":       {osc("7501;state=done:msg=" + b64(strings.Repeat("a", 2049))), ""},
		"a sequence over 4096 bytes":         {osc("7501;state=done:x=" + strings.Repeat("a", 4096)), ""},
		"blocked before failed":              {osc("7501;state=error:id=a") + osc("7501;state=blocked:id=b") + osc("7501;state=error:id=c"), "needs_you|||"},
		"working before done":                {osc("7501;state=working:id=a") + osc("7501;state=done:id=b"), "working|||"},
		"app of the nearest parent":          {osc("7501;state=idle:app=make") + osc("7501;state=working:id=build/test"), "working||make|"},
		"clear takes the children":           {osc("7501;state=working:id=a/b") + osc("7501;state=done:id=ab") + osc("7501;state=clear:id=a"), "done|||"},
		"clear alone takes everything":       {osc("7501;state=working:id=a") + working + osc("7501;state=clear"), ""},
		"a prompt ends work":                 {working + osc("133;A"), ""},
		"a prompt keeps done":                {osc("7501;state=done") + osc("133;A;cl=m"), "done|||"},
		"a full reset ends all":              {osc("7501;state=done") + "\x1bc", ""},
		"soft reset and other screen do not": {osc("7501;state=done") + "\x1b[!p\x1b[?1049h", "done|||"},
		"OSC 9 text":                         {osc("9;Approve this?"), "needs_you|||Approve this?"},
		"OSC 9 with other ConEmu numbers":    {osc("9;1;500") + osc("9;12"), ""},
		"OSC 9;9 is the folder":              {osc(`9;9;C:\work`), ""},
		"OSC 777":                            {osc("777;notify;Pi;Turn finished"), "needs_you|||Pi: Turn finished"},
		"OSC 777 of another kind":            {osc("777;precmd"), ""},
		"OSC 99 simple":                      {osc("99;;Hello"), "needs_you|||Hello"},
		"OSC 99 in parts":                    {osc("99;i=1:d=0;Hel") + osc("99;i=1:d=0:p=title;lo") + osc("99;i=1:p=body:e=1;"+b64("there")), "needs_you|||Hello: there"},
		"OSC 99 unfinished":                  {osc("99;i=1:d=0;Hello"), ""},
		"OSC 99 query and close":             {osc("99;i=1:p=?;") + osc("99;i=1:p=close;"), ""},
		"progress":                           {osc("9;4;1;50"), "working|||"},
		"progress without a percentage":      {osc("9;4;3"), "working|||"},
		"progress failed":                    {osc("9;4;2"), "failed|||"},
		"progress taken back":                {osc("9;4;1;50") + osc("9;4;0;"), ""},
		"7501 wins over older signals":       {osc("9;x") + working + osc("9;done?") + osc("9;4;2") + osc("777;notify;a;b") + osc("99;;c"), "working||claude-code|"},
		"older signals after its end":        {working + osc("7501;state=clear") + osc("9;Next?"), "needs_you|||Next?"},
		"a named clear ends them too":        {osc("9;x") + osc("7501;state=clear:id=a"), ""},
		"the plain bell says nothing":        {"\x07", ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := shownAs(test.output); got != test.want {
				t.Fatalf("shows %q, want %q", got, test.want)
			}
		})
	}
}

func TestProgramStatusIsBounded(t *testing.T) {
	var tracker identificationTracker
	for i := range maxStatusRecords + 10 {
		tracker.Consume([]byte(osc(fmt.Sprintf("7501;state=done:id=r%d", i))))
	}
	if _, oldest := tracker.status.records["r9"]; oldest || len(tracker.status.records) != maxStatusRecords {
		t.Fatalf("%d records, the oldest kept: %v", len(tracker.status.records), oldest)
	}
	tracker.Consume([]byte(strings.Repeat(osc("7501;?"), 1000)))
	if got := tracker.status.takeAnswers(); got != strings.Repeat(statusAnswer, maxStatusAnswers) || tracker.status.takeAnswers() != "" {
		t.Fatalf("%d bytes of answers", len(got))
	}
}

func TestDoneStaysUntilLookedAtAndBlockedUntilAnswered(t *testing.T) {
	at := time.Now()
	var p programStatus
	p.osc("7501", "state=done", at)
	p.lookedAt(false, at.Add(-time.Second))
	if describe(&p) == "" {
		t.Fatal("typing before it was done counted as having seen it")
	}
	p.lookedAt(false, at.Add(time.Second))
	if describe(&p) != "" {
		t.Fatal("done stayed after the person typed")
	}
	p.osc("7501", "state=blocked", at)
	p.lookedAt(true, time.Time{})
	if p.shown().State != terminaldetails.StatusNeedsYou || p.noticeAt(at, false) != "" {
		t.Fatal("a question looked at is still open, but no news")
	}
	p.osc("7501", "state=clear", at)
	p.osc("9", "Approve?", at)
	p.lookedAt(true, time.Time{})
	if describe(&p) != "" {
		t.Fatal("a notification stayed after it was seen")
	}
}

func TestNotices(t *testing.T) {
	start := time.Now()
	var p programStatus
	step := func(after time.Duration, report string, present bool, want string) {
		t.Helper()
		at := start.Add(after)
		if report != "" {
			p.osc("7501", report, at)
		}
		if got := p.noticeAt(at, present); got != want {
			t.Fatalf("after %s: notice %q, want %q", after, got, want)
		}
	}
	step(0, "state=working", false, "")
	step(10*time.Second, "state=done", false, "") // short work
	step(20*time.Second, "state=working", false, "")
	step(50*time.Second, "state=blocked", true, "")           // they typed a moment ago
	step(55*time.Second, "", false, "needs_you")              // and are gone
	step(56*time.Second, "state=blocked", false, "needs_you") // the same again is no news
	step(60*time.Second, "state=working", false, "")          // answered
	step(65*time.Second, "state=blocked", false, "")          // too soon after the last
	step(86*time.Second, "", false, "needs_you")              // it still waits
	step(90*time.Second, "state=working", false, "")          //
	step(3*time.Minute, "state=done", false, "done")          // worked since 0:20
	step(3*time.Minute+time.Second, "state=idle", false, "")  //
	step(10*time.Minute, "state=error", false, "")            // it never worked
	step(11*time.Minute, "state=clear", false, "")            //
}

func TestOneProgramOfTwoEnds(t *testing.T) {
	at, group := time.Now(), 1
	p := programStatus{foreground: func() int { return group }}
	p.osc("7501", "state=working:id=a", at)
	group = 2
	p.osc("7501", "state=working:id=b", at)
	p.ended = func(g int) bool { return g == 1 }
	p.endGroups()
	p.osc("9", "older", at)
	if got := describe(&p); got != "working|||" {
		t.Fatalf("an older signal was read while a program speaks the protocol: %q", got)
	}
	p.ended = func(int) bool { return true }
	p.osc("9", "older", at)
	if got := describe(&p); got != "needs_you|||older" {
		t.Fatalf("shows %q once both are gone", got)
	}
}

// A program that said it is done and quit, or the shell itself, does not silence the programs after it.
func TestOlderSignalsAreReadOnceTheProtocolsProgramIsGone(t *testing.T) {
	for _, last := range []string{"state=done", "state=idle", "state=clear:id=a"} {
		for _, speaker := range []int{1, 0} { // 0: the shell
			at, group := time.Now(), speaker
			p := programStatus{foreground: func() int { return group }, ended: func(g int) bool { return g != group }}
			p.osc("7501", "state=working:id=a", at)
			p.osc("7501", last, at)
			p.osc("9", "its own", at)
			if got := describe(&p); strings.Contains(got, "its own") {
				t.Fatalf("%s: an older signal of the same program was read: %q", last, got)
			}
			group = 2
			p.lookedAt(true, time.Time{})
			p.osc("9", "older", at)
			if got := describe(&p); got != "needs_you|||older" {
				t.Fatalf("%s, group %d: the next program shows %q", last, speaker, got)
			}
		}
	}
}
