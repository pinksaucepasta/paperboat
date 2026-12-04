package tunnelcert

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// challengeComment marks every TXT record Present writes, so SweepStale finds the ones a failed or never-run
// Cleanup (a crash mid-issuance) left behind, and nothing else in the zone.
const challengeComment = "paperboat-acme-challenge"

// sweepPages bounds one sweep to 500 records; the rest wait for the next sweep.
const sweepPages = 5

// StaleChallengeSweeper deletes DNS-01 TXT records older than age.
type StaleChallengeSweeper interface {
	SweepStale(ctx context.Context, age time.Duration) error
}

// SweepStale deletes this provider's challenge TXT records created more than age ago (cert-manager and lego
// clean up only in-process; this retries what they would leak). Every deletion is tried; failures are joined.
func (p *CloudflareDNSProvider) SweepStale(ctx context.Context, age time.Duration) error {
	ctx = certificateContext(ctx)
	if p == nil || p.baseURL == nil || p.tokens == nil || age <= 0 {
		return ErrDNSChallengeUnavailable
	}
	token, err := p.tokens.Resolve(ctx, p.tokenReference)
	if err != nil {
		return cloudflareFailure(ErrDNSChallengeUnavailable, "Cloudflare credential resolution failed", 0, err)
	}
	if len(token) == 0 || len(token) > maxCloudflareTokenBytes || strings.ContainsAny(string(token), "\r\n\x00") {
		return fmt.Errorf("%w: Cloudflare credential resolution failed", ErrDNSChallengeUnavailable)
	}
	defer clearBytes(token)
	cutoff := time.Now().Add(-age)
	base := "zones/" + url.PathEscape(p.zoneID) + "/dns_records"
	var stale []string
	for page := 1; page <= sweepPages; page++ {
		var list struct {
			Success bool `json:"success"`
			Result  []struct {
				ID        string    `json:"id"`
				Type      string    `json:"type"`
				Name      string    `json:"name"`
				Comment   string    `json:"comment"`
				CreatedOn time.Time `json:"created_on"`
			} `json:"result"`
			ResultInfo struct {
				TotalPages int `json:"total_pages"`
			} `json:"result_info"`
		}
		query := url.Values{"type": {"TXT"}, "comment.exact": {challengeComment}, "per_page": {"100"}, "page": {strconv.Itoa(page)}}
		if err := p.request(ctx, http.MethodGet, base+"?"+query.Encode(), token, nil, &list); err != nil {
			return err
		}
		if !list.Success {
			return ErrDNSChallengeUnavailable
		}
		for _, r := range list.Result {
			// Checked here too: a filter the API ignored must never let other TXT records (SPF, DKIM) through.
			if r.Type == "TXT" && r.Comment == challengeComment && validProviderID(r.ID) && !r.CreatedOn.IsZero() && r.CreatedOn.Before(cutoff) && p.txtWriteAllowed(r.Name) {
				stale = append(stale, r.ID)
			}
		}
		if page >= list.ResultInfo.TotalPages {
			break
		}
	}
	var errs []error
	for _, id := range stale {
		errs = append(errs, p.request(ctx, http.MethodDelete, base+"/"+url.PathEscape(id), token, nil, nil))
	}
	return errors.Join(errs...)
}

// SweepStale sweeps every distinct provider that can.
func (z *DNS01Zones) SweepStale(ctx context.Context, age time.Duration) error {
	if z == nil {
		return ErrDNSChallengeUnavailable
	}
	seen := map[StaleChallengeSweeper]bool{}
	var errs []error
	for _, provider := range z.providers {
		if s, ok := provider.(StaleChallengeSweeper); ok && !seen[s] {
			seen[s] = true
			errs = append(errs, s.SweepStale(ctx, age))
		}
	}
	return errors.Join(errs...)
}

// staleChallengeAge is past any issuance that could still need its record (ACME and propagation timeouts are
// at most 10 minutes each, the issuance lock at most 15).
const staleChallengeAge = time.Hour

// sweepEvery is how often challenge records a failed cleanup left are retried; sweepTimeout bounds one sweep
// so a slow DNS API never holds the caller's certificate work for long.
const (
	sweepEvery   = 15 * time.Minute
	sweepTimeout = 2 * time.Minute
)

// SweepStaleChallenges deletes challenge records a failed or interrupted cleanup left behind, at most once per
// sweepEvery per issuer; callers run it from their periodic loop.
func (i *ACMEIssuer) SweepStaleChallenges(ctx context.Context) error {
	s, ok := i.dnsSweeper()
	if !ok {
		return nil
	}
	i.sweepMu.Lock()
	if time.Since(i.swept) < sweepEvery {
		i.sweepMu.Unlock()
		return nil
	}
	i.swept = time.Now()
	i.sweepMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, sweepTimeout)
	defer cancel()
	return s.SweepStale(ctx, staleChallengeAge)
}

func (i *ACMEIssuer) dnsSweeper() (StaleChallengeSweeper, bool) {
	if i == nil {
		return nil, false
	}
	s, ok := i.dns.(StaleChallengeSweeper)
	return s, ok
}
