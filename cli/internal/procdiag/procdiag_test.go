package procdiag

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
)

func TestSanitizeRemovesDirectoriesArgumentsAndLabels(t *testing.T) {
	raw := "goroutine 7 [chan receive, 5 minutes] {account: alice@example.com}:\n" +
		"main.(*owner).serve(0xc000123456, {0xdeadbeef, 0x10})\n" +
		"\t/home/alice/src/pb/serve.go:42 +0x1d\n" +
		"created by main.start in goroutine 1\n" +
		"\tC:/Users/Bob Smith/pb/start.go:7 +0x2\n" +
		"token=secret-value\n" +
		"# labels: {\"host\":\"studio-alice\"}\n" +
		"panic: /home/alice private text\n" +
		"heap profile: 1: 1024 [2: 2048] @ heap/1048576\n" +
		"1: 1024 [2: 2048] @ 0x47a1b2 0x47a1c3\n" +
		"#\t0x47a1b2\tmain.alloc+0x12\t\t/Users/John Smith/go/pkg/alloc.go:9\n" +
		"--- mutex:\ncycles/second=1000000000\nsampling period=100\n1200 4 @ 0x1 0x2\n" +
		"# Alloc = 123\n# DebugGC = false\n# Stack = 1 / 2\n# Home = /home/alice\n"
	text, truncated := Sanitize([]byte(raw), MaximumProfileBytes)
	want := "goroutine 7 [chan receive, 5 minutes]:\n" +
		"main.(*owner).serve(...)\n" +
		"\tserve.go:42\n" +
		"created by main.start in goroutine 1\n" +
		"\tstart.go:7\n" +
		"heap profile: 1: 1024 [2: 2048] @ heap/1048576\n" +
		"1: 1024 [2: 2048] @\n" +
		"#\tmain.alloc+0x12\talloc.go:9\n" +
		"--- mutex:\ncycles/second=1000000000\nsampling period=100\n1200 4 @\n" +
		"# Alloc = 123\n# DebugGC = false\n# Stack = 1 / 2\n"
	if truncated || string(text) != want {
		t.Fatalf("truncated=%v text:\n%s", truncated, text)
	}
	again, _ := Sanitize(text, MaximumProfileBytes)
	if !bytes.Equal(again, text) {
		t.Fatalf("sanitizing twice changes the text:\n%s", again)
	}
}

func TestSanitizeCutsAtALine(t *testing.T) {
	raw := strings.Repeat("main.wait(0x1)\n", 1000)
	text, truncated := Sanitize([]byte(raw), 100)
	if !truncated || len(text) > 100 || !strings.HasSuffix(string(text), "main.wait(...)\n"+truncatedLine+"\n") {
		t.Fatalf("truncated=%v len=%d text=%q", truncated, len(text), text)
	}
}

// The real runtime output must survive the sanitizer, and nothing of it may keep a directory or an address argument.
func TestCollectReadsEveryProfileOfARunningProcess(t *testing.T) {
	EnableSampling()
	defer func() { runtime.SetMutexProfileFraction(0); runtime.SetBlockProfileRate(0) }()
	var lock sync.Mutex
	acquired := 0 // guarded by lock
	for range 400 {
		var wait sync.WaitGroup
		lock.Lock()
		wait.Add(1)
		go func() { defer wait.Done(); lock.Lock(); defer lock.Unlock(); acquired++ }()
		runtime.Gosched()
		lock.Unlock()
		wait.Wait()
	}
	if acquired != 400 {
		t.Fatalf("%d of 400 contenders took the lock", acquired)
	}
	// One block longer than the sampling period is always in the block profile.
	slow := make(chan struct{})
	time.AfterFunc(2*blockSampleNanoseconds*time.Nanosecond, func() { close(slow) })
	<-slow
	blocked := make(chan struct{})
	release := make(chan struct{})
	go parkForProfile(blocked, release)
	<-blocked
	defer close(release)
	absolute := regexp.MustCompile(`(?m)(^|\t)([A-Za-z]:)?[/\\]`)
	for _, name := range Profiles {
		profile, err := Collect(name)
		if err != nil || len(profile.Text) == 0 || len(profile.Text) > MaximumProfileBytes {
			t.Fatalf("%s: err=%v len=%d", name, err, len(profile.Text))
		}
		if absolute.Match(profile.Text) || bytes.Contains(profile.Text, []byte("(0x")) {
			t.Fatalf("%s keeps a directory or arguments:\n%s", name, profile.Text)
		}
		if name == "goroutine" && !(bytes.Contains(profile.Text, []byte("parkForProfile(...)\n\tprocdiag_test.go:")) && bytes.Contains(profile.Text, []byte("goroutine "))) {
			t.Fatalf("goroutine dump lost the parked goroutine:\n%s", profile.Text)
		}
		if name == "heap" && !bytes.HasPrefix(profile.Text, []byte("heap profile: ")) {
			t.Fatalf("heap profile lost its header:\n%.300s", profile.Text)
		}
		// A bundle and a peer's answer are sanitized again: nothing may be lost the second time.
		if again, _ := Sanitize(profile.Text, MaximumProfileBytes); !bytes.Equal(again, profile.Text) {
			t.Fatalf("%s: sanitizing again changes the text:\n%.600s", name, again)
		}
		if name == "mutex" && !bytes.HasPrefix(profile.Text, []byte("--- mutex:\n")) {
			t.Fatalf("mutex profile:\n%.300s", profile.Text)
		}
		if name == "block" && !bytes.Contains(profile.Text, []byte("#\t")) {
			t.Fatalf("block profile has no frames:\n%.300s", profile.Text)
		}
	}
	if _, err := Collect("allocs"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an unlisted profile: %v", err)
	}
}

//go:noinline
func parkForProfile(blocked, release chan struct{}) {
	close(blocked)
	<-release
}

func TestPackedProfileFitsOneFrameAndUnpacks(t *testing.T) {
	var big bytes.Buffer
	for big.Len() < MaximumProfileBytes-1024 {
		fmt.Fprintf(&big, "pkg.f%x%x%x(...)\n", rand.Uint64(), rand.Uint64(), rand.Uint64())
	}
	answer, err := pack(Profile{Name: "goroutine", Text: big.Bytes()})
	if err != nil || !answer.Valid() || !answer.Truncated || len(answer.Data) == 0 {
		t.Fatalf("err=%v len=%d truncated=%v", err, len(answer.Data), answer.Truncated)
	}
	profile, err := Unpack("goroutine", answer)
	if err != nil || !profile.Truncated || !bytes.HasSuffix(profile.Text, []byte(truncatedLine+"\n")) || !bytes.HasPrefix(big.Bytes(), bytes.TrimSuffix(profile.Text, []byte(truncatedLine+"\n"))) {
		t.Fatalf("err=%v truncated=%v", err, profile.Truncated)
	}
}

// A peer's answer is bounded and sanitized again.
func TestUnpackBoundsAndSanitizesAPeerAnswer(t *testing.T) {
	var packed bytes.Buffer
	writer := gzip.NewWriter(&packed)
	_, _ = writer.Write([]byte("/home/alice/secret\nmain.run(0x1)\n"))
	for range 8 {
		_, _ = writer.Write(bytes.Repeat([]byte("main.run(0x1)\n"), 100_000))
	}
	_ = writer.Close()
	profile, err := Unpack("goroutine", Answer{Data: packed.Bytes()})
	if err != nil || !profile.Truncated || len(profile.Text) > MaximumProfileBytes || bytes.Contains(profile.Text, []byte("alice")) || bytes.Contains(profile.Text, []byte("0x1")) {
		t.Fatalf("err=%v len=%d truncated=%v", err, len(profile.Text), profile.Truncated)
	}
	for _, bad := range []Answer{{}, {Data: []byte("not gzip")}, {Data: make([]byte, MaximumPackedBytes+1)}} {
		if _, err := Unpack("goroutine", bad); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%d bytes accepted: %v", len(bad.Data), err)
		}
	}
}

func TestGatherStopsAskingASilentPeerAndReportsWhatAnswered(t *testing.T) {
	calls := map[string]int{}
	peer := func(_ context.Context, process, item string) (Answer, error) {
		calls[process]++
		if process == ProcessWorker {
			return Answer{}, errors.New("no worker")
		}
		return Local(item)
	}
	collected := GatherProfiles(t.Context(), peer)
	if len(collected) != 3*len(Profiles) || calls[ProcessWorker] != 1 || calls[ProcessHostd] != len(Profiles) {
		t.Fatalf("entries=%d calls=%v", len(collected), calls)
	}
	for _, entry := range collected {
		if entry.Missing != (entry.Process == ProcessWorker) || !entry.Missing && entry.Profile.Name == "goroutine" && len(entry.Profile.Text) == 0 {
			t.Fatalf("%s %s missing=%v", entry.Process, entry.Profile.Name, entry.Missing)
		}
	}
	report := GatherDrops(t.Context(), peer)
	if report.Daemon == nil || report.Hostd == nil || report.Worker != nil {
		t.Fatalf("report=%+v", report)
	}
	if alone := GatherDrops(t.Context(), nil); alone.Daemon == nil || alone.Hostd != nil || alone.Worker != nil {
		t.Fatalf("no peer: %+v", alone)
	}
}

func TestVersionItemAnswersTheRunningRelease(t *testing.T) {
	answer, err := Local(ItemVersion)
	if err != nil || !ValidItem(ItemVersion) || !answer.Valid() || answer.Version != buildinfo.Version {
		t.Fatalf("answer=%+v err=%v", answer, err)
	}
	if (Answer{Version: strings.Repeat("1", maximumVersionBytes+1)}).Valid() || (Answer{Version: "1", Drops: &Drops{}}).Valid() {
		t.Fatal("an unbounded or mixed version answer is valid")
	}
}
