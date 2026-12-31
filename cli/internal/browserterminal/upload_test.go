package browserterminal

import (
	"testing"
	"time"
)

// line is a simulated way to the machine: bytes leave one after another at rate and arrive delay later.
type line struct {
	rate  float64 // bytes per second
	delay time.Duration
	free  time.Time
}

func (l *line) report(now time.Time, n int64) time.Time {
	if l.free.Before(now) {
		l.free = now
	}
	l.free = l.free.Add(time.Duration(float64(n) / l.rate * float64(time.Second)))
	return l.free.Add(l.delay)
}

// simulate sends size bytes over l and returns how long it took and the longest queue once the start,
// which looks for the line's rate and overshoots it once, is over.
func simulate(p *uploadPace, l *line, size int64) (time.Duration, time.Duration) {
	type report struct {
		at     time.Time
		offset int64
	}
	start := time.Unix(1000, 0)
	now, sent, got := start, int64(0), int64(0)
	var reports []report
	var queue time.Duration
	p.begin(0)
	for got < size {
		if n := min(uploadFrameBytes, size-sent); n > 0 && sent+n-got <= p.window {
			sent += n
			p.sending(sent, now)
			reports = append(reports, report{l.report(now, n), sent})
			if now.Sub(start) > 2*time.Second+10*l.delay {
				queue = max(queue, l.free.Sub(now))
			}
			continue
		} else if n > 0 {
			p.full = true
		}
		now, got = reports[0].at, reports[0].offset
		reports = reports[1:]
		p.received(got, sent, now)
	}
	return now.Sub(start), queue
}

func TestUploadPaceFillsTheLineWithoutQueueing(t *testing.T) {
	for _, test := range []struct {
		name  string
		mbit  float64
		delay time.Duration
		size  int64
	}{
		{"home line, far edge", 50, 350 * time.Millisecond, 200 << 20},
		{"slow line", 5, 60 * time.Millisecond, 100 << 20},
		{"fast line, far edge", 300, 350 * time.Millisecond, 500 << 20},
		{"same network", 940, time.Millisecond, 500 << 20},
	} {
		p, rate := &uploadPace{}, test.mbit*125_000
		took, queue := simulate(p, &line{rate: rate, delay: test.delay}, test.size)
		ideal := time.Duration(float64(test.size)/rate*float64(time.Second)) + test.delay
		if took > ideal*5/4+3*time.Second {
			t.Errorf("%s: %v, the line needs %v", test.name, took, ideal)
		}
		// A key waits for the queue: near the target, and on a slow line at most the time the smallest window and a frame take.
		if bound := max(3*uploadQueueTarget, time.Duration(float64(2*uploadWindowMin)/rate*float64(time.Second))); queue > bound {
			t.Errorf("%s: a queue of %v, want at most %v", test.name, queue, bound)
		}
		t.Logf("%s: %v of %v, queue %v, window %d KiB", test.name, took.Round(time.Millisecond), ideal.Round(time.Millisecond), queue.Round(time.Millisecond), p.window>>10)
	}
}

// A line that gets longer (another network) is measured again instead of reading its delay as a queue for good.
func TestUploadPaceMeasuresALongerLineAgain(t *testing.T) {
	p := &uploadPace{}
	simulate(p, &line{rate: 10 << 20, delay: 5 * time.Millisecond}, 20<<20)
	took, _ := simulate(p, &line{rate: 10 << 20, delay: 400 * time.Millisecond}, 1<<30)
	if took > 160*time.Second {
		t.Fatalf("1 GiB at 10 MiB/s took %v after the line got longer", took)
	}
}

// The second leg's window opens while the first ones pass, which makes each round trip up to half longer. That is not a
// queue: the pace goes on doubling, so a far line is full after a few round trips.
func TestUploadPaceOpensAFarLine(t *testing.T) {
	p, now, end := &uploadPace{}, time.Unix(1000, 0), int64(0)
	p.begin(0)
	for round := range 7 {
		end += p.window
		p.full = true
		p.sending(end, now)
		now = now.Add(300 * time.Millisecond)
		if round > 0 {
			now = now.Add(140 * time.Millisecond)
		}
		p.received(end, end, now)
	}
	if p.window != uploadWindowMax {
		t.Fatalf("a window of %d KiB after seven round trips, want %d KiB", p.window>>10, uploadWindowMax>>10)
	}
}
