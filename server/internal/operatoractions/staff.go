package operatoractions

import (
	"context"
	"reflect"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorauth"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// Operator management kinds act on operator accounts, not customer resources: they take no revision (operators
// have none) and only an admin may run them.
func isStaffKind(kind string) bool { return strings.HasPrefix(kind, "operator_") }

// auditResource is what the audit event is about: for an invitation the new operator, otherwise the target.
func auditResource(kind, target string, result Result) string {
	// Made by the action, or a host name as it is stored, not as it was typed.
	if kind == "operator_create" || kind == "ip_block_add" || strings.HasPrefix(kind, "publication_") {
		return result.ResourceID
	}
	return target
}

// inputFits refuses what a kind does not take: an operator action has no revision, no legal flag, and only the
// fields of its own kind; every other kind needs a revision and none of the operator fields.
func inputFits(kind string, in Input) bool {
	switch kind {
	case "ip_block_add":
		rest := in
		rest.CIDR, rest.EndsAt = "", ""
		return in.CIDR != "" && reflect.DeepEqual(rest, Input{})
	case "ip_block_remove":
		return reflect.DeepEqual(in, Input{})
	}
	if in.Note != "" && !events[kind].sent || in.ReportID != "" && kind != "publication_block" {
		return false
	}
	if in.Legal && kind != "publication_block" && kind != "publication_unblock" {
		return false // only a hostname takedown has a legal flag
	}
	if in.CIDR != "" || (kind != "account_ban" && len(in.BlockIPs) > 0) || (kind != "account_ban" && kind != "team_ban" && in.Subscriptions != "") {
		return false
	}
	if in.Subscriptions != "" && !slices.Contains([]string{"keep", "period_end", "immediate"}, in.Subscriptions) || len(in.BlockIPs) > MaxBanIPBlocks {
		return false
	}
	if isEntitlementKind(kind) {
		return in.Revision == 0 && !in.Legal && in.Email == "" && in.Role == "" && in.SessionID == "" && in.ProductCode == "" && in.Days == 0 && in.Quantity == 0 &&
			(kind == "entitlement_grant") == (in.Entitlement != "") && (kind == "entitlement_grant" || (in.Amount == 0 && in.EndsAt == "")) && (kind == "entitlement_revoke") == (in.GrantID != "")
	}
	if kind == "account_sessions_revoke" && len(in.SessionID) <= 128 {
		in.SessionID = "" // empty: every one
	}
	if !isStaffKind(kind) {
		noOperatorFields := in.Email == "" && in.Role == "" && in.SessionID == "" && in.Entitlement == "" && in.Amount == 0 && in.EndsAt == "" && in.GrantID == ""
		grant := in.ProductCode != "" || in.Days != 0 || in.Quantity != 0
		switch kind {
		case "plan_grant":
			return in.Revision >= 1 && noOperatorFields && in.ProductCode != "" && in.Days >= 1 && in.Days <= maxGrantDays && in.Quantity >= 0 && in.Quantity <= teams.MaximumMembers()
		default:
			return in.Revision >= 1 && noOperatorFields && !grant
		}
	}
	create, revoke := kind == "operator_create", kind == "operator_sessions_revoke"
	return in.Revision == 0 && !in.Legal && (create || (in.Email == "" && in.Role == "")) && (revoke || in.SessionID == "") && (!revoke || in.SessionID != "") && (!create || (in.Email != "" && in.Role != ""))
}

func staffAction(ctx context.Context, tx *db.Tx, actor, kind, target string, in Input, out *Result) error {
	var err error
	switch kind {
	case "operator_create":
		var invitation operatorauth.Invitation
		if invitation, err = operatorauth.InviteTx(ctx, tx, in.Email, in.Role); err == nil {
			expires := invitation.ExpiresAt
			*out = Result{ResourceID: invitation.OperatorID, State: "invited", SetupToken: invitation.Token, ExpiresAt: &expires}
		}
	case "operator_disable", "operator_enable":
		var state string
		if state, err = operatorauth.SetDisabledTx(ctx, tx, actor, target, kind == "operator_disable"); err == nil {
			*out = Result{ResourceID: target, State: state}
		}
	case "operator_mfa_reset":
		if err = operatorauth.ResetMFATx(ctx, tx, actor, target); err == nil {
			*out = Result{ResourceID: target, State: "mfa_reset"}
		}
	case "operator_sessions_revoke":
		var revoked int64
		if revoked, err = operatorauth.RevokeSessionsTx(ctx, tx, actor, target, in.SessionID); err == nil {
			*out = Result{ResourceID: target, State: "sessions_revoked", Revoked: revoked}
		}
	}
	return mapStaffError(err)
}

func mapStaffError(err error) error {
	switch {
	case err == nil:
		return nil
	case operatorExpectedErrorOnly(err, operatorauth.ErrForbidden):
		return ErrForbidden
	case operatorExpectedErrorOnly(err, operatorauth.ErrNotFound):
		return ErrNotFound
	case operatorExpectedErrorOnly(err, operatorauth.ErrConflict):
		return ErrConflict
	case operatorExpectedErrorOnly(err, operatorauth.ErrInvalid):
		return ErrInvalid
	}
	return err
}
