// Package analytics is the PostHog project this server sends its product events to and reads the numbers of the admin panel's
// Analytics page from: a setting of the admin panel (serversettings), its personal API key the setting's secret.
package analytics

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/posthogquery"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
	"github.com/pinksaucepasta/paperboat/server/internal/serversettings"
)

const setting = "analytics"

// Source answers the admin panel's Analytics page. Both sources give the same numbers.
type Source interface {
	Site(ctx context.Context, days int) (posthogquery.Site, error)
	Console(ctx context.Context, days int) (posthogquery.Console, error)
}

// Sources picks the one that is set now: PostHog once an admin connected a project to read, this server's own counters until then.
type Sources struct {
	PostHog *posthogquery.Live
	Own     Source
}

func (s Sources) Current(ctx context.Context) (Source, error) {
	service, err := s.PostHog.Service(ctx)
	if err != nil {
		return nil, err
	}
	if service.Configured() {
		return service, nil
	}
	return s.Own, nil
}

// CountsOwn is whether the page shows this server's own counters, so that they must count. A PostHog that is down, or whose key
// is refused or lost, is still the source: only an admin takes it away.
func (s Sources) CountsOwn(ctx context.Context) (bool, error) {
	service, err := s.PostHog.Service(ctx)
	if errors.Is(err, ErrKeyLost) {
		return false, nil
	}
	return err == nil && !service.Configured(), err
}

// ErrKeyNeeded means: the stored personal API key must not go to another host.
var ErrKeyNeeded = errors.New("another PostHog needs its personal API key")

// ErrKeyLost means: the stored personal API key was encrypted with a key this server no longer has.
var ErrKeyLost = errors.New("the personal API key can no longer be decrypted")

// Shown is what the admin panel shows: never the personal API key.
type Shown struct {
	Settings
	// KeyLost: see ErrKeyLost. The Analytics page has no numbers until the key is entered again.
	KeyLost bool `json:"key_lost,omitempty"`
}

// Invalid says which value cannot be used.
type Invalid string

func (e Invalid) Error() string { return string(e) }

// Settings are the two halves, each complete or empty: where events go, and where the numbers are read. EventsKey is made to
// be public, every browser that sends an event has it.
type Settings struct {
	EventsHost string `json:"events_host"`
	EventsKey  string `json:"events_key"`
	Host       string `json:"host"`
	ProjectID  string `json:"project_id"`
}

// Input is what an admin sets. An empty PersonalKey keeps the stored one.
type Input struct {
	Settings
	PersonalKey string `json:"personal_key"`
}

// A numeric project id, or @current: PostHog resolves it to the one project a project-scoped personal key belongs to.
var (
	projectID = regexp.MustCompile(`^([0-9]{1,20}|@current)$`)
	apiKey    = regexp.MustCompile(`^[A-Za-z0-9_-]{1,512}$`)
)

func httpsOrigin(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && len(raw) <= 300 && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && u.Fragment == "" && (u.Path == "" || u.Path == "/")
}

func (in Input) clean() (Input, error) {
	for _, v := range []*string{&in.EventsHost, &in.EventsKey, &in.Host, &in.ProjectID, &in.PersonalKey} {
		*v = strings.TrimSpace(*v)
	}
	switch {
	case in.EventsHost == "" && in.Host == "":
		return in, Invalid("Enter where events go, where the numbers are read, or both.")
	case (in.EventsHost != "" || in.EventsKey != "") && !httpsOrigin(in.EventsHost):
		return in, Invalid("The address events go to must be like https://eu.i.posthog.com, without a path.")
	case in.EventsHost != "" && !apiKey.MatchString(in.EventsKey):
		return in, Invalid("Enter the project API key that events are sent with.")
	case (in.Host != "" || in.ProjectID != "" || in.PersonalKey != "") && !httpsOrigin(in.Host):
		return in, Invalid("The PostHog address must be like https://eu.posthog.com, without a path.")
	case in.Host != "" && !projectID.MatchString(in.ProjectID):
		return in, Invalid("The project ID must be a number, or @current.")
	case in.PersonalKey != "" && !apiKey.MatchString(in.PersonalKey):
		return in, Invalid("This personal API key cannot be used.")
	}
	return in, nil
}

// Read is what holds now; nothing is set at first.
func Read(ctx context.Context, q serversettings.Queryer) (Settings, error) {
	s, _, _, err := serversettings.Get[Settings](ctx, q, setting)
	return s, err
}

// Show is Read with whether the stored key can still be used.
func Show(ctx context.Context, store *db.DB) (Shown, error) {
	s, sealed, _, err := serversettings.Get[Settings](ctx, store.Pool(), setting)
	if err != nil {
		return Shown{}, err
	}
	lost, err := keyLost(s, sealed, store.Unseal)
	return Shown{Settings: s, KeyLost: lost}, err
}

func keyLost(s Settings, sealed []byte, unseal func([]byte) ([]byte, error)) (bool, error) {
	if s.Host == "" { // no key belongs to it
		return false, nil
	}
	_, err := unseal(sealed)
	if errors.Is(err, secrets.ErrDecrypt) {
		return true, nil
	}
	return false, err
}

// Query is where the numbers are read, with its key.
func Query(ctx context.Context, store *db.DB) (posthogquery.Config, error) {
	s, sealed, _, err := serversettings.Get[Settings](ctx, store.Pool(), setting)
	if err != nil || s.Host == "" {
		return posthogquery.Config{}, err
	}
	key, err := store.Unseal(sealed)
	if errors.Is(err, secrets.ErrDecrypt) {
		err = ErrKeyLost
	}
	return posthogquery.Config{Host: s.Host, ProjectID: s.ProjectID, Key: string(key)}, err
}

// Save sets the PostHog project for admin.
func Save(ctx context.Context, store *db.DB, admin string, in Input) (Shown, error) {
	in, err := in.clean()
	if err != nil {
		return Shown{}, err
	}
	return Shown{Settings: in.Settings}, change(ctx, store, func(ctx context.Context, tx *db.Tx, before Settings) error {
		if in.Host != "" && in.PersonalKey == "" && !strings.EqualFold(strings.TrimRight(before.Host, "/"), strings.TrimRight(in.Host, "/")) {
			return ErrKeyNeeded
		}
		if in.Host != "" && in.PersonalKey == "" {
			s, sealed, _, err := serversettings.Get[Settings](ctx, tx, setting)
			if err != nil {
				return err
			}
			if lost, err := keyLost(s, sealed, tx.Unseal); err != nil {
				return err
			} else if lost {
				return ErrKeyLost
			}
		}
		if in.Host == "" { // the key goes with what it was for
			if err := serversettings.RemoveTx(ctx, tx, setting); err != nil {
				return err
			}
		}
		if err := serversettings.SetTx(ctx, tx, setting, in.Settings, []byte(in.PersonalKey), admin); err != nil {
			return err
		}
		changes := differences(before, in.Settings)
		if in.PersonalKey != "" {
			changes = append(changes, audit.Change{Field: "personal_key", After: "changed"})
		}
		return eventTx(ctx, tx, admin, "analytics.changed", changes)
	})
}

// Remove takes PostHog away: no events are sent, and the page has the numbers of this server.
func Remove(ctx context.Context, store *db.DB, admin string) error {
	return change(ctx, store, func(ctx context.Context, tx *db.Tx, before Settings) error {
		if before == (Settings{}) {
			return nil
		}
		if err := serversettings.RemoveTx(ctx, tx, setting); err != nil {
			return err
		}
		return eventTx(ctx, tx, admin, "analytics.removed", differences(before, Settings{}))
	})
}

func change(ctx context.Context, store *db.DB, write func(context.Context, *db.Tx, Settings) error) error {
	return store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('analytics',0))`); err != nil {
			return err
		}
		before, err := Read(ctx, tx)
		if err != nil {
			return err
		}
		return write(ctx, tx, before)
	})
}

func differences(before, after Settings) (out []audit.Change) {
	for _, c := range []audit.Change{
		{Field: "events_host", Before: before.EventsHost, After: after.EventsHost},
		{Field: "host", Before: before.Host, After: after.Host},
		{Field: "project_id", Before: before.ProjectID, After: after.ProjectID},
	} {
		if c.Before != c.After {
			out = append(out, c)
		}
	}
	if before.EventsKey != after.EventsKey {
		out = append(out, audit.Change{Field: "events_key", After: "changed"})
	}
	return out
}

func eventTx(ctx context.Context, tx *db.Tx, admin, event string, changes []audit.Change) error {
	return audit.NewWriter(nil).WriteTx(ctx, tx, audit.Event{ActorUserID: admin, ActorType: audit.ActorAdmin, EventType: event,
		ResourceType: "analytics", ResourceID: "analytics", Changes: changes})
}
