package httpapi

import (
	"context"
	"crypto/subtle"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/carrierauth"
	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	serverdiagnostics "github.com/pinksaucepasta/paperboat/server/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
)

// LeaseAttachmentMachineProofVerifier adapts the existing enrollment proof
// verifier to the canonical tunnel-attachment HTTP boundary. Account and
// machine identity come only from VerifyMachineRequest; neither is accepted
// from the request body.
type LeaseAttachmentMachineProofVerifier struct {
	identities machineRequestVerifier
}

func NewLeaseAttachmentMachineProofVerifier(identities machineRequestVerifier) (*LeaseAttachmentMachineProofVerifier, error) {
	if identities == nil {
		return nil, fmt.Errorf("tunnel attachment machine verifier is unavailable")
	}
	return &LeaseAttachmentMachineProofVerifier{identities: identities}, nil
}

func (v *LeaseAttachmentMachineProofVerifier) VerifyMachineRequest(ctx context.Context, r *http.Request, body []byte) (carrierauth.MachineProof, error) {
	if v == nil || v.identities == nil || r == nil || ctx == nil {
		return carrierauth.MachineProof{}, carrierauth.ErrUnauthorized
	}
	authorization := r.Header.Values("Authorization")
	identityValues := r.Header.Values("X-Paperboat-Machine-Identity")
	proofValues := r.Header.Values("X-Paperboat-Machine-Proof")
	if len(authorization) != 1 || len(identityValues) != 1 || len(proofValues) != 1 {
		return carrierauth.MachineProof{}, carrierauth.ErrUnauthorized
	}
	parts := strings.Fields(authorization[0])
	identity := identityValues[0]
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || parts[1] == "" || identity == "" || subtle.ConstantTimeCompare([]byte(parts[1]), []byte(identity)) != 1 {
		return carrierauth.MachineProof{}, carrierauth.ErrUnauthorized
	}
	proof, err := base64url.Decode(proofValues[0])
	if err != nil || len(proof) == 0 {
		return carrierauth.MachineProof{}, carrierauth.ErrUnauthorized
	}
	claims, err := v.identities.VerifyMachineRequest(ctx, identity, proof, r.Method, r.URL.Path, body)
	if err != nil {
		if machineProofRejected(err) {
			if reason := controlplane.ProofRejectionReason(err); reason != "" {
				// A fixed reason code (no credential or request content) names the check that refused it.
				serverdiagnostics.LoggerWithRequest(ctx, slog.Default()).WarnContext(ctx, "machine proof rejected", "reason", reason, "route", r.Pattern)
			}
			return carrierauth.MachineProof{}, carrierauth.ErrUnauthorized
		}
		return carrierauth.MachineProof{}, fmt.Errorf("verify tunnel attachment machine proof: %w", err)
	}
	if claims.UserID == "" || claims.MachineID == "" || claims.OperationID == "" || claims.InstallationGeneration <= 0 {
		return carrierauth.MachineProof{}, carrierauth.ErrUnauthorized
	}
	return carrierauth.MachineProof{
		UserID: claims.UserID, MachineID: claims.MachineID,
		OperationID: claims.OperationID, InstallationGeneration: uint64(claims.InstallationGeneration),
	}, nil
}
