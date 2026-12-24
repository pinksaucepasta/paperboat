package httpapi

import (
	"context"

	"github.com/pinksaucepasta/paperboat/server/internal/apitokens"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
)

// What the handlers of Options.Extend share with the core's: the same answers, sign-in checks and request limits.
var (
	WriteError            = writeError
	WriteErrorDetails     = writeErrorDetails
	WriteJSON             = writeJSON
	WriteWorkspaceError   = writeWorkspaceError
	NoStore               = noStore
	DecodeStrictJSON      = decodeStrictJSON
	LimitJSON             = limitEnvironmentJSON
	ReadInventoryQuery    = readInventoryQuery
	InventoryPagination   = inventoryPagination
	PrincipalFromContext  = principalFromContext
	AccountFromRequest    = vaultScopePrincipal
	RequireAuth           = requireAuth
	RequireAnyAuth        = requireAnyAuth
	RequireScope          = requireScope
	RequireCSRF           = requireCSRF
	OperatorRoute         = operatorRoute
	OperatorPageLimit     = operatorPageLimit
	OperatorMutationError = operatorMutationError
	OperatorMutation      = operatorMutation
	OperatorRead          = operatorRead
)

// WithUser is ctx as an authenticated request of user carries it, with the API token that authenticated it (nil: a
// browser): how a test calls those handlers directly.
func WithUser(ctx context.Context, user auth.User, token *apitokens.Principal) context.Context {
	return context.WithValue(ctx, authContextKey{}, principal{User: user, APIToken: token})
}
