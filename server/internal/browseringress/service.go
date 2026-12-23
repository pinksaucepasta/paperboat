// Package browseringress composes the current viewer's authority with the exact, current connector and
// route binding for browser ingress, so the edge forwards a browser request only when both hold.
// Readiness and renewals advance an immutable lease revision.
package browseringress

import (
	"context"
	"database/sql"
	"errors"
	wire "github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"log/slog"
	"net"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/accountingauthority"
	"github.com/pinksaucepasta/paperboat/server/internal/browseraccess"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/ingressprojection"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/privateaccess"
)

type NativeIngressAuthority interface {
	AuthorizeIngress(context.Context, privateaccess.AuthorizeInput) (privateaccess.Decision, error)
}

// Service composes current viewer authority with the current exact connector
// target. Both ingress and the machine's independent admission call this owner.
type Service struct {
	Native NativeIngressAuthority
	DB     *db.DB
	Access *browseraccess.Service
	Quota  accountingauthority.QuotaChecker
	// Visitor signs the visitor assertion of gated routes with Issuer; nil sends none.
	Visitor *mint.Provider
	Issuer  string
}

// visitorAssertionLifetime bounds the assertion an app receives; apps verify it on arrival, and a
// longer window than the decision's tolerates clock skew between Paperboat and the app.
const visitorAssertionLifetime = 5 * time.Minute

func (s *Service) Resolve(ctx context.Context, a browseraccess.Authorization, node, epoch string) (wire.IngressDecision, error) {
	var d wire.IngressDecision
	var err error
	policyGeneration := int64(0)
	if a.ResourceKind == "lazy_policy" {
		policyGeneration = a.ResourceGeneration
		var expiry time.Time
		var tunnel, route string
		var routeGeneration int64
		err = s.DB.Pool().QueryRow(ctx, browseraccess.LazyTunnelSQL, a.ResourceID, a.ResourceGeneration, "", "", a.IssuedAt).Scan(&tunnel, &route, &routeGeneration, &expiry)
		if err != nil {
			if err == pgx.ErrNoRows {
				return d, wire.ErrIngressDenied
			}
			return d, err
		}
		a.ResourceKind, a.ResourceID, a.RouteID = "tunnel", tunnel, route
		if expiry.Before(a.ExpiresAt) {
			a.ExpiresAt = expiry
		}
	}
	if a.ResourceKind != "tunnel" {
		return d, refused(ctx, a, "resource_kind")
	}
	source := ingressprojection.SQLIngressSource{DB: s.DB}
	leased := a.RouteID == a.ResourceID // the route of a temporary tunnel
	viewerRules := policyGeneration == 0
	if viewerRules {
		if a.ViewerPolicyGeneration < 1 {
			return d, refused(ctx, a, "viewer_policy_missing")
		}
		policyGeneration = a.ViewerPolicyGeneration
	}
	switch {
	case leased && a.NavigationGated:
		d, err = source.Lease(ctx, node, epoch, "public", a.ResourceID, a.Hostname)
	case leased:
		d, err = source.Lease(ctx, node, epoch, a.AccessMode, a.ResourceID, a.Hostname)
	case a.NavigationGated:
		// Free plan: the route is public at the edge; this sign-in or key only lets the request through its gate. The
		// public projection keeps its entitlement check but records no public accounting binding here (ReadOnly):
		// this decision's own grant binding is recorded below (recordUsage). Without it the projection asked an
		// accounting authority it has no quota checker for, and every owner sign-in on a Free tunnel answered 503
		// (2026-11-30, support_7dd7f9b5…).
		source.ReadOnly = true
		d, err = source.NavigationGatedRoute(ctx, node, epoch, a.RouteID, a.Hostname)
	default:
		d, err = source.RestrictedRoute(ctx, node, epoch, a.AccessMode, a.RouteID, a.Hostname)
	}
	if err != nil {
		if err == pgx.ErrNoRows || err == wire.ErrIngressDenied {
			refused(ctx, a, "no_edge_decision")
			return d, ErrNoEdgeDecision
		}
		return d, failed(ctx, a, "edge_decision", err)
	}
	if viewerRules && d.PolicyGeneration != uint64(a.ViewerPolicyGeneration) {
		return wire.IngressDecision{}, refused(ctx, a, "viewer_policy_generation")
	}
	b := &d.Binding
	switch {
	case b.AccountID != a.OwnerAccountID:
		return wire.IngressDecision{}, refused(ctx, a, "owner")
	case !leased && b.ResourceGeneration != uint64(a.ResourceGeneration): // a leased route has a revision of its own
		return wire.IngressDecision{}, refused(ctx, a, "resource_generation")
	case b.RouteID != a.RouteID, !leased && b.RouteGeneration != uint64(a.RouteGeneration):
		return wire.IngressDecision{}, refused(ctx, a, "route")
	case b.Hostname != a.Hostname:
		return wire.IngressDecision{}, refused(ctx, a, "hostname")
	}
	b.Audience = a.AccessMode
	d.PolicyGeneration = uint64(policyGeneration)
	d.PrincipalID = a.AccountID
	d.GrantID = a.GrantID
	d.GrantGeneration = uint64(a.GrantGeneration)
	if d.GrantGeneration == 0 {
		d.GrantGeneration = 1
	}
	d.MembershipGeneration = uint64(a.MembershipGeneration)
	d.IssuedAt = a.IssuedAt
	if a.ExpiresAt.Before(d.ExpiresAt) {
		d.ExpiresAt = a.ExpiresAt
	}
	d.DecisionID = a.GrantID
	d.Action = "view"
	if err = d.Validate(time.Now().UTC()); err != nil {
		slog.WarnContext(ctx, "browser ingress refused", "step", "decision_invalid", "resource_kind", a.ResourceKind, "resource_id", a.ResourceID, "route_id", a.RouteID,
			"binding_invalid", d.Binding.Validate() != nil, "lifetime", d.ExpiresAt.Sub(d.IssuedAt).String(), "principal_valid", wire.ValidateIdentifier(d.PrincipalID) == nil,
			"grant_valid", wire.ValidateIdentifier(d.GrantID) == nil, "decision_valid", wire.ValidateIdentifier(d.DecisionID) == nil, "policy_generation", d.PolicyGeneration,
			"process_generation", d.ProcessGeneration, "config_generation", d.ConfigGeneration, "assignment_generation", d.AssignmentGeneration)
		return wire.IngressDecision{}, err
	}
	if err := s.recordUsage(ctx, a, d); err != nil {
		if errors.Is(err, wire.ErrIngressDenied) {
			return wire.IngressDecision{}, refused(ctx, a, "usage_binding")
		}
		return wire.IngressDecision{}, failed(ctx, a, "usage", err)
	}
	if s.Visitor != nil && a.AccessMode != "public" && a.AccountID != "" && !a.AccessKey {
		var email string
		if err := s.DB.Pool().QueryRow(ctx, `SELECT primary_email FROM users WHERE id=$1`, a.AccountID).Scan(&email); err != nil && err != pgx.ErrNoRows {
			return wire.IngressDecision{}, err
		}
		now := time.Now().UTC()
		expires := now.Add(visitorAssertionLifetime)
		if a.SessionExpiresAt.After(now) && a.SessionExpiresAt.Before(expires) {
			expires = a.SessionExpiresAt
		}
		if d.VisitorAssertion, err = s.Visitor.SignVisitorAssertion(s.Issuer, a.Hostname, a.AccountID, email, a.TeamID, now, expires); err != nil {
			return wire.IngressDecision{}, err
		}
	}
	return d, nil
}

func (s *Service) recordUsage(ctx context.Context, a browseraccess.Authorization, d wire.IngressDecision) error {
	b := d.Binding
	team := a.TeamID
	if team == "" {
		if err := s.DB.SQL().QueryRowContext(ctx, `SELECT coalesce(owner_team_id,'') FROM user_machines WHERE id=$1 AND environment_id=$2 AND user_id=$3`, b.HostID, b.EnvironmentID, b.AccountID).Scan(&team); err != nil {
			if err == sql.ErrNoRows {
				return wire.ErrIngressDenied
			}
			return err
		}
	}
	actor := a.OwnerAccountID
	if team != "" {
		actor = a.AccountID
	}
	// A throttled workspace is still admitted: its edge carries the traffic at the throttled rate.
	err := accountingauthority.Record(ctx, s.DB, accountingauthority.Binding{
		ID: "grant:" + a.GrantID, Node: d.EdgeNodeID, Environment: b.EnvironmentID,
		Route: b.RouteID, Revision: int64(b.RouteGeneration), User: actor, Team: team,
		IssuedAt: d.IssuedAt, ExpiresAt: d.ExpiresAt,
	}, s.Quota)
	if errors.Is(err, accountingauthority.ErrThrottled) {
		return nil
	}
	return err
}

// failed logs the step and cause of a browser ingress decision that could not be made (the edge sees 503), then
// returns the error unchanged. The cause is the error text, never a credential. An edge request that was cancelled
// (its visitor left) is not a failure and logs nothing.
func failed(ctx context.Context, a browseraccess.Authorization, step string, err error) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return err
	}
	slog.WarnContext(ctx, "browser ingress failed", "step", step, "resource_kind", a.ResourceKind, "resource_id", a.ResourceID, "route_id", a.RouteID, "cause", err.Error())
	return err
}

// ErrNoEdgeDecision means the grant checked out, but the edge's route has no current decision to stand on (a carrier
// moving, an edge not yet assigned, its machine offline or removed). The visitor is not refused: control answers 409
// route_unavailable and the edge shows its retryable "machine offline or reconnecting" page.
var ErrNoEdgeDecision = errors.New("browser ingress: no current edge decision for the route")

// refused logs which check refused a browser ingress decision (no credentials), then answers the
// ordinary denial; the edge cannot tell the steps apart, operators can.
func refused(ctx context.Context, a browseraccess.Authorization, step string) error {
	slog.WarnContext(ctx, "browser ingress refused", "step", step, "resource_kind", a.ResourceKind, "resource_id", a.ResourceID, "route_id", a.RouteID)
	return wire.ErrIngressDenied
}
