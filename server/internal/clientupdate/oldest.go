package clientupdate

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// OldestPB is the oldest pb this server release works with, the minimum it brings along. Raise it in the change that stops
// working with an older pb, to the last release that has what the change needs.
const OldestPB = "2026.12.23.3"

// oldestGrace is how long pb below a newly raised OldestPB keeps working; it warns, and updates itself, from the first day.
const oldestGrace = 14 * 24 * time.Hour

// oldest is OldestPB for a server that names a version of pb, else "".
func (s *Service) oldest() string {
	if own, ok := ParseVersion(s.version); ok {
		if oldest, _ := ParseVersion(OldestPB); Compare(oldest, own) <= 0 {
			return OldestPB
		}
	}
	return ""
}

// belowOldest reports a minimum lower than the one this release brings; none at all is lower too.
func (s *Service) belowOldest(minimum string) bool {
	oldest := s.oldest()
	if oldest == "" {
		return false
	}
	value, ok := ParseVersion(minimum)
	needed, _ := ParseVersion(oldest)
	return !ok || Compare(value, needed) < 0
}

// RaiseToOldest writes this release's own minimum at its first start, enforced after oldestGrace. An operator's higher one
// stays. Several servers starting at once raise it once.
func (s *Service) RaiseToOldest(ctx context.Context) error {
	if s.oldest() == "" {
		return nil
	}
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		p, err := scanPolicy(tx.QueryRow(ctx, selectPolicy+` FOR UPDATE`, s.component))
		if err != nil || !s.belowOldest(p.MinimumVersion) {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE paperboat.client_update_policy SET revision=revision+1, minimum_version=$1, reason='', enforce_at=$2 WHERE component=$3`,
			s.oldest(), time.Now().UTC().Add(oldestGrace), s.component)
		return err
	})
}

// named is the policy this server answers with: with the version it names, and without a minimum above that version (a newer
// server wrote it, beside this one or before it went back), which no pb of this server could reach.
func (s *Service) named(p Policy) Policy {
	p = clonePolicy(p)
	p.ServerVersion = s.version
	if own, ok := ParseVersion(s.version); ok {
		if minimum, set := ParseVersion(p.MinimumVersion); set && Compare(minimum, own) > 0 {
			p.MinimumVersion, p.Reason, p.EnforceAt = "", "", nil
		}
	}
	return p
}
