package procdiag

import (
	"context"
	"time"
)

// Peer asks another service on this machine (ProcessHostd or ProcessWorker) for one item.
type Peer func(ctx context.Context, process, item string) (Answer, error)

// Unavailable is the one reason given for a missing profile: the process is not running, is an older version, or did
// not answer in time.
const Unavailable = "unavailable"

// Collected is one profile of one process, or the note that it is missing.
type Collected struct {
	Process string
	Profile Profile
	Missing bool
}

const (
	peerCallTimeout = 5 * time.Second
	// profilesTimeout bounds all peer calls of one bundle, well inside the minute the bugreport request has.
	profilesTimeout = 15 * time.Second
	// dropsTimeout bounds what `pb status --json` waits for hostd and the worker.
	dropsTimeout = time.Second
)

// GatherProfiles reads this process's profiles as the daemon's, then asks peer for hostd's and the worker's. A process
// that does not answer is asked no more.
func GatherProfiles(ctx context.Context, peer Peer) []Collected {
	ctx, cancel := context.WithTimeout(ctx, profilesTimeout)
	defer cancel()
	result := make([]Collected, 0, 3*len(Profiles))
	for _, name := range Profiles {
		profile, err := Collect(name)
		profile.Name = name
		result = append(result, Collected{Process: ProcessDaemon, Profile: profile, Missing: err != nil})
	}
	for _, process := range []string{ProcessHostd, ProcessWorker} {
		silent := peer == nil
		for _, name := range Profiles {
			entry := Collected{Process: process, Profile: Profile{Name: name}, Missing: true}
			if !silent {
				callCtx, stop := context.WithTimeout(ctx, peerCallTimeout)
				answer, err := peer(callCtx, process, name)
				stop()
				if err != nil {
					silent = true
				} else if profile, unpackErr := Unpack(name, answer); unpackErr == nil {
					entry.Profile, entry.Missing = profile, false
				}
			}
			result = append(result, entry)
		}
	}
	return result
}

// GatherDrops is this process's counts as the daemon's, with hostd's and the worker's when they answer.
func GatherDrops(ctx context.Context, peer Peer) Report {
	own := LocalDrops()
	report := Report{Daemon: &own}
	if peer == nil {
		return report
	}
	ctx, cancel := context.WithTimeout(ctx, dropsTimeout)
	defer cancel()
	for _, process := range []string{ProcessHostd, ProcessWorker} {
		if answer, err := peer(ctx, process, ItemDrops); err == nil && answer.Valid() {
			report.Set(process, answer.Drops)
		}
	}
	return report
}
