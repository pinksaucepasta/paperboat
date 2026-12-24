package rootupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/shared/clientupdate"
	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
)

// Which version this computer runs. The server it is registered with names one, its own, and this updater goes up to it.
// The name is only a wish: the bytes, their digest and whether the version may be installed at all come from our signed
// list (tuf.go). Going down happens in two places, both started by a person at this computer: ToServer after the question
// `pb update --to-server-version` asks, and Join before a computer that belongs nowhere joins its server.

const (
	serverName     = "server.json" // the server's last word, for when it cannot be reached
	askServerLimit = 15 * time.Second
)

// serverWord is what this computer's server last said about pb.
type serverWord struct {
	Server    string     `json:"server"`            // who said it: another server's word never counts here
	Version   string     `json:"version,omitempty"` // empty: the server is no release and names none
	Minimum   string     `json:"minimum,omitempty"`
	EnforceAt *time.Time `json:"enforce_at,omitempty"`
	reached   bool
}

var (
	// ErrServerSilent: the server cannot be reached and never named a version to this computer.
	ErrServerSilent = errors.New("your server cannot be reached, so this computer does not know which version of pb it needs; try again when it answers")
	// ErrBelongsToServer: Join is only for a computer that belongs nowhere yet.
	ErrBelongingUnknown = errors.New("Paperboat is still starting or was stopped, so it cannot tell whether this computer belongs to a server; its pb stays as it is")
	ErrBelongsToServer  = errors.New("this computer already belongs to a Paperboat server; `pb update --to-server-version` goes to that server's version")
)

// Why a named version cannot be installed (Status.State carries the first two).
const (
	unavailableWithdrawn = "withdrawn"
	unavailableUnknown   = "unknown"
	unavailableNotStable = "not_stable"
)

// versionUnavailable is a named version our signed list does not let this computer install.
type versionUnavailable struct {
	reason, text string
	cause        error
}

func (e *versionUnavailable) Error() string { return e.text }
func (e *versionUnavailable) Unwrap() error { return e.cause }

func withdrawnVersion(version string) error {
	return &versionUnavailable{reason: unavailableWithdrawn, cause: ErrReleaseRevoked, text: version + " was withdrawn. Your admin must update the server."}
}

// unavailableVersion words the signed list's answer to version; any other failure stays as it is.
func unavailableVersion(version string, err error) error {
	switch {
	case errors.Is(err, bootstrap.ErrVersionUnknown):
		return &versionUnavailable{reason: unavailableUnknown, cause: err, text: "This server names a version of pb that does not exist. Tell your admin."}
	case errors.Is(err, bootstrap.ErrVersionNotStable):
		return &versionUnavailable{reason: unavailableNotStable, cause: err, text: version + " is not released for everybody yet. This computer gets it once it is."}
	}
	return err
}

func unavailableReason(err error) string {
	var unavailable *versionUnavailable
	if errors.As(err, &unavailable) {
		return unavailable.reason
	}
	return ""
}

func (u *Updater) server() string {
	if u.deps.Server == nil {
		return ""
	}
	return u.deps.Server()
}

// askServer asks the server which version it runs and which it needs at least. When it does not answer, its last word stays
// valid: an update that is already due still runs, because the files come from us.
func (u *Updater) askServer(ctx context.Context) (serverWord, error) {
	server := u.server()
	if server == "" || u.deps.AskServer == nil {
		return serverWord{}, ErrServerSilent
	}
	askCtx, cancel := context.WithTimeout(ctx, askServerLimit)
	defer cancel()
	policy, err := u.deps.AskServer(askCtx, server)
	if err == nil {
		word := wordOf(server, policy)
		if err := writeJSON(serverName, word); err != nil {
			u.deps.Log.Warn("the server's version is not kept", "error", err)
		}
		return word, nil
	}
	word, found := keptWord(server)
	if !found {
		return serverWord{}, errors.Join(ErrServerSilent, err)
	}
	u.deps.Log.Info("the server cannot be reached; its last named version stays valid", "version", word.Version, "error", err)
	return word, nil
}

func wordOf(server string, policy clientupdate.Policy) serverWord {
	word := serverWord{Server: server, reached: true}
	if validVersion(policy.ServerVersion) {
		word.Version = policy.ServerVersion
	}
	if validVersion(policy.MinimumVersion) {
		word.Minimum, word.EnforceAt = policy.MinimumVersion, policy.EnforceAt
	}
	return word
}

func keptWord(server string) (serverWord, bool) {
	var word serverWord
	found, err := readJSON(serverName, &word)
	if err != nil || !found || word.Server != server || word.Version != "" && !validVersion(word.Version) || word.Minimum != "" && !validVersion(word.Minimum) {
		return serverWord{}, false
	}
	return word, true
}

// below reports a release the server no longer supports, and whether the date from which it is refused has passed. A build of
// one's own has no place in the order of versions and is never forced.
func (w serverWord) below(version string, now time.Time) (below, overdue bool) {
	if w.Minimum == "" || !validVersion(version) || compareVersion(version, w.Minimum) >= 0 {
		return false, false
	}
	return true, w.EnforceAt == nil || !now.Before(*w.EnforceAt)
}

// resolved asks the signed list for exactly version; a source that answers with another one is refused.
func resolved(ctx context.Context, resolve func(context.Context, string) (Release, bool, error), version string) (Release, bool, error) {
	release, found, err := resolve(ctx, version)
	if err != nil || !found {
		return Release{}, false, err
	}
	if release.Version != version {
		return Release{}, false, ErrInvalidRelease
	}
	return release, true, nil
}

// ToServer is `pb update --to-server-version`: up to the server's version at once, or down to it. Down needs agreed, the
// version the person said yes to; without it the answer is Result "older" and nothing changes. The version is the one the
// server names now, asked by this service itself, never one the caller chose.
func (u *Updater) ToServer(ctx context.Context, agreed string) (json.RawMessage, error) {
	ctx, cancel, source, err := u.startManual(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()
	word, err := u.askServer(ctx)
	if err != nil {
		return nil, err
	}
	if word.Version == "" || !validVersion(u.deps.Version) || compareVersion(word.Version, u.deps.Version) >= 0 {
		return u.upTo(ctx, source, word)
	}
	if !word.reached {
		return nil, errors.New("your server cannot be reached; going to an older version needs its answer. Try again when it answers")
	}
	if agreed != "" && agreed != word.Version {
		return nil, fmt.Errorf("your server names %s now, not %s; run the command again", word.Version, agreed)
	}
	return u.goDown(ctx, source, word.Version, agreed != "")
}

// goDown installs an older version. It never runs without a person's yes, and only between versions that keep their data in
// the same format: the older one could not read what this one wrote.
func (u *Updater) goDown(ctx context.Context, source Source, version string, agreed bool) (json.RawMessage, error) {
	release, found, err := resolved(ctx, source.ResolveManual, version)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("%s cannot be installed now; try again later", version)
	}
	if release.DataFormat != releaseindex.DataFormat {
		return json.Marshal(Outcome{Result: "add_again", From: u.deps.Version, To: version, At: u.now()})
	}
	if !agreed {
		return json.Marshal(Outcome{Result: "older", From: u.deps.Version, To: version, At: u.now()})
	}
	u.deps.Log.Info("going to an older version, as asked at this computer", "from", u.deps.Version, "to", version)
	return u.applied(ctx, source, release)
}

// Join brings pb to the version of the server this computer is about to join, up or down, before anything is saved. Only an
// administrator reaches it (adminapi.OpJoinVersion): the version comes from the caller, because no server is recorded yet.
func (u *Updater) Join(ctx context.Context, version string) (json.RawMessage, error) {
	ctx, cancel, source, err := u.startManual(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()
	if u.deps.Belongs == nil {
		return nil, ErrBelongingUnknown
	}
	if belongs, err := u.deps.Belongs(ctx); err != nil {
		return nil, errors.Join(ErrBelongingUnknown, err)
	} else if belongs {
		return nil, ErrBelongsToServer
	}
	if !validVersion(version) || !validVersion(u.deps.Version) {
		return nil, fmt.Errorf("%w: pb goes from one release to another", ErrInvalidRelease)
	}
	if compareVersion(version, u.deps.Version) < 0 {
		return u.goDown(ctx, source, version, true)
	}
	return u.upTo(ctx, source, serverWord{Version: version, reached: true})
}

// startManual is the start of every update a person asks for.
func (u *Updater) startManual(ctx context.Context) (context.Context, context.CancelFunc, Source, error) {
	if err := u.deps.Supported(); err != nil {
		if errors.Is(err, ErrUnsupported) {
			if word, askErr := u.askServer(ctx); askErr == nil && word.Version != "" {
				err = fmt.Errorf("%w (your server runs %s)", err, word.Version)
			}
		}
		return nil, nil, nil, err
	}
	if err := ensureStateDir(statedir.UpdateDir()); err != nil {
		return nil, nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, manualTimeout)
	machineID := u.machineID(ctx)
	var err error
	if machineID == "" {
		machineID, err = cohortID()
	}
	var source Source
	if err == nil {
		source, err = u.deps.NewSource(machineID)
	}
	if err != nil {
		cancel()
		return nil, nil, nil, err
	}
	return ctx, cancel, source, nil
}

// upTo installs the version word names when it is newer than the running one; otherwise it says how the two compare.
func (u *Updater) upTo(ctx context.Context, source Source, word serverWord) (json.RawMessage, error) {
	running := u.deps.Version
	if word.Version == "" || compareVersion(word.Version, running) <= 0 {
		u.available.Store("")
		outcome := Outcome{Result: "up_to_date", From: running, To: word.Version, At: u.now(), ServerSilent: !word.reached}
		switch {
		case word.Version == "":
			outcome.Result = "no_version"
		case compareVersion(word.Version, running) < 0:
			outcome.Result = "newer"
		}
		return json.Marshal(outcome)
	}
	release, found, err := resolved(ctx, source.ResolveManual, word.Version)
	if err != nil {
		if reason := unavailableReason(err); reason != "" {
			u.available.Store("")
			u.unavailable.Store(reason)
			return nil, err // nothing was attempted: the last update's record stays
		}
		u.record(Outcome{Result: "failed", From: running, To: word.Version, Error: err.Error()})
		return nil, err
	}
	u.unavailable.Store("")
	if !found {
		u.available.Store("")
		return json.Marshal(Outcome{Result: "up_to_date", From: running, At: u.now()})
	}
	u.available.Store(release.Version)
	pruneBad(release.Version)
	return u.applied(ctx, source, release)
}

func (u *Updater) applied(ctx context.Context, source Source, release Release) (json.RawMessage, error) {
	outcome, err := u.apply(ctx, source, release, false, nil)
	if err != nil {
		return nil, err
	}
	return json.Marshal(outcome)
}

// loaded reads one of the updater's string marks.
func loaded(value interface{ Load() any }) string {
	text, _ := value.Load().(string)
	return text
}

// stateWord is the one word pb, the menu bar and the console show for how this computer stands to its server's version.
func (u *Updater) stateWord(state Status, word serverWord) string {
	if state.Pending != nil {
		return "updating"
	}
	if reason := loaded(&u.unavailable); reason == unavailableWithdrawn || reason == unavailableUnknown {
		return reason
	}
	if state.Available != "" && compareVersion(state.Available, state.Version) > 0 && !slices.Contains(state.Bad, state.Available) {
		below, _ := word.below(state.Version, u.deps.Now())
		switch {
		case state.Held != "":
			return "held"
		case below:
			return "needed"
		case !state.Automatic:
			return "available"
		}
		return "waiting"
	}
	if word.Version != "" && validVersion(state.Version) && compareVersion(word.Version, state.Version) < 0 {
		return "newer"
	}
	return ""
}
