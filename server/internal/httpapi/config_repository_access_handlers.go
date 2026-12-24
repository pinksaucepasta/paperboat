package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
)

func configRepositoryAccessIssue(service *controlplane.ConfigRepositoryAccessService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		body, err := io.ReadAll(io.LimitReader(r.Body, 4097))
		if err != nil || len(body) > 4096 || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			writeError(w, r, http.StatusBadRequest, "access_invalid", "Repository access request is invalid.")
			return
		}
		var input struct {
			OperationID string `json:"operation_id"`
			Direction   string `json:"direction"`
		}
		decoder := json.NewDecoder(bytes.NewReader(body))
		if decoder.Decode(&input) != nil || !errors.Is(decoder.Decode(&struct{}{}), io.EOF) {
			writeError(w, r, http.StatusBadRequest, "access_invalid", "Repository access request is invalid.")
			return
		}
		proof, proofErr := base64url.Decode(r.Header.Get("X-Paperboat-Machine-Proof"))
		identity := strings.TrimSpace(r.Header.Get("X-Paperboat-Machine-Identity"))
		credential, credentialOK := bearerToken(r)
		if proofErr != nil || identity == "" || !credentialOK {
			writeError(w, r, http.StatusUnauthorized, "access_invalid", "Repository access authorization is invalid.")
			return
		}
		access, err := service.Issue(r.Context(), identity, credential, proof, body, r.Method, r.URL.Path, strings.TrimSpace(input.OperationID), strings.TrimSpace(input.Direction))
		if err != nil {
			writeConfigRepositoryAccessIssueError(w, r, err)
			return
		}
		noStore(w)
		writeJSON(w, http.StatusOK, SuccessResponse{Data: access})
	}
}

// writeConfigRepositoryAccessIssueError maps a refused machine repository-access issuance.
func writeConfigRepositoryAccessIssueError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, controlplane.ErrAssignmentRepositoryRefused):
		writeError(w, r, http.StatusConflict, configRepositoryRefusedCode, configRepositoryRefusedMessage)
	case errors.Is(err, controlplane.ErrConfigRepositoryAccessReplay):
		writeError(w, r, http.StatusConflict, "operation_conflict", "Repository access operation conflicts with an earlier request.")
	case errors.Is(err, controlplane.ErrConfigRepositoryUnreachable):
		writeError(w, r, http.StatusConflict, configRepositoryUnreachableCode, configRepositoryUnreachableMessage, err)
	case errors.Is(err, controlplane.ErrConfigRepositoryAccessUncertain):
		writeError(w, r, http.StatusServiceUnavailable, "access_uncertain", "Repository access issuance outcome is uncertain.", err)
	case errors.Is(err, controlplane.ErrConfigRepositoryAccessInvalid):
		logHTTPRejection(r, http.StatusUnauthorized, "access_invalid", err)
		writeError(w, r, http.StatusUnauthorized, "access_invalid", "Repository access authorization is invalid.")
	default:
		writeError(w, r, http.StatusServiceUnavailable, "configuration_unavailable", "Repository access is temporarily unavailable.", err)
	}
}

func configRepositoryReadAccess(service *controlplane.ConfigRepositoryAccessService, recipeRepositories interface {
	ReadsRepository(ctx context.Context, recipeID, repositoryID string) (bool, error)
}, rules interface {
	MachineRule(ctx context.Context, userID, machineID string) (controlplane.ConfigMachineRuleView, error)
}) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		// A recipe machine reads only the repository its recipe names (recipeRoute lets it reach here).
		if p.Client != nil && p.Client.RecipeID != "" {
			allowed, err := recipeMayReadRepository(r.Context(), p, r.PathValue("repository_id"), recipeRepositories, rules)
			if err != nil {
				writeError(w, r, http.StatusServiceUnavailable, "access_uncertain", "The recipe's repository could not be checked; retry.", err)
				return
			}
			if !allowed {
				writeRecipeRouteRefusal(w, r)
				return
			}
		}
		var in struct {
			URL string `json:"url"`
		}
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		access, err := service.IssueReadAccess(r.Context(), p.User.ID, r.PathValue("repository_id"), in.URL)
		if err != nil {
			writeConfigRepositoryReadAccessError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: access})
	}
}

// A deleted repository, or one the owner's GitHub authorization no longer reaches, is final (409, not retryable):
// before, it was a retryable 503 "retry after service recovery" forever (P-09).
const (
	configRepositoryRefusedCode    = "repository_not_allowed"
	configRepositoryRefusedMessage = "The team's access policy does not let this machine use this repository. Run pb config sync apply to use the one it names, or ask an owner or admin of the team."

	configRepositoryUnreachableCode    = "repository_unreachable"
	configRepositoryUnreachableMessage = "The config repository is gone, or GitHub no longer gives Paperboat access to it. Reconnect GitHub in the console, or choose another repository with pb config sync apply --repository."
)

func writeConfigRepositoryReadAccessError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, controlplane.ErrAssignmentRepositoryRefused) {
		writeError(w, r, http.StatusConflict, configRepositoryRefusedCode, configRepositoryRefusedMessage)
		return
	}
	if errors.Is(err, controlplane.ErrConfigRepositoryUnreachable) {
		writeError(w, r, http.StatusConflict, configRepositoryUnreachableCode, configRepositoryUnreachableMessage, err)
		return
	}
	if errors.Is(err, controlplane.ErrConfigRepositoryAccessInvalid) {
		writeError(w, r, http.StatusBadRequest, "repository_read_access_unavailable", "Read access is unavailable; verify repository ownership and current authorization.")
		return
	}
	if errors.Is(err, controlplane.ErrConfigRepositoryAccessUncertain) {
		writeError(w, r, http.StatusServiceUnavailable, "access_uncertain", "Provider read access could not be confirmed. Keep the support reference and retry after service recovery.", err)
		return
	}
	writeError(w, r, http.StatusServiceUnavailable, "configuration_unavailable", "Repository read authorization could not be revalidated. Keep the support reference and retry after service recovery.", err)
}

// recipeMayReadRepository: the repository the recipe's [config] names, or, for a recipe without one,
// the repository the workspace policy's config_sync tag rule picks for this machine (F11-06).
func recipeMayReadRepository(ctx context.Context, p principal, repositoryID string, recipeRepositories interface {
	ReadsRepository(ctx context.Context, recipeID, repositoryID string) (bool, error)
}, rules interface {
	MachineRule(ctx context.Context, userID, machineID string) (controlplane.ConfigMachineRuleView, error)
}) (bool, error) {
	if recipeRepositories != nil {
		if allowed, err := recipeRepositories.ReadsRepository(ctx, p.Client.RecipeID, repositoryID); err != nil || allowed {
			return allowed, err
		}
	}
	if rules == nil || p.Client.MachineID == "" {
		return false, nil
	}
	rule, err := rules.MachineRule(ctx, p.User.ID, p.Client.MachineID)
	if err != nil {
		return false, err
	}
	return rule.Matched && rule.RepositoryID == repositoryID, nil
}
