package localapi

import (
	"context"
	"encoding/json"
	"net/http"
)

// LocalIdentity is GET /v1/local/identity: the enrolled machine and whether this computer is signed in. paperboatd
// (root) asks it for update cohorts and eligibility instead of reading the login user's state (AMENDMENT 1 B8).
type LocalIdentity struct {
	MachineID string `json:"machine_id"` // "" while not enrolled
	// Generation is the machine's installation generation (0 while not enrolled): paperboatd binds a signed managed-SSH
	// CA set to it.
	Generation uint64 `json:"generation,omitempty"`
	SignedIn   bool   `json:"signed_in"`
	Sessions   bool   `json:"sessions"` // a sessions owner (pb daemon __sessions) serves this login user
}

func (i LocalIdentity) Validate() error {
	if i.MachineID != "" && !safeValue(i.MachineID) {
		return ErrInvalidResponse
	}
	return nil
}

// identity answers GET /v1/local/identity from ServerConfig.Identity.
func (s *Server) identity(writer http.ResponseWriter, request *http.Request, requestID string) {
	if request.Method != http.MethodGet {
		writer.Header().Set("Allow", http.MethodGet)
		writeError(writer, http.StatusMethodNotAllowed, requestID, "method_not_allowed", "local API method not allowed")
		return
	}
	if request.URL.RawQuery != "" || request.ContentLength != 0 || s.config.Identity == nil {
		writeError(writer, http.StatusBadRequest, requestID, "invalid_request", "identity request is invalid")
		return
	}
	requestCtx, cancel := context.WithTimeout(request.Context(), s.config.Timeout)
	defer cancel()
	identity, err := s.config.Identity(requestCtx)
	if err == nil {
		err = identity.Validate()
	}
	if err != nil {
		writeError(writer, http.StatusServiceUnavailable, requestID, "identity_unavailable", "the machine identity is unavailable")
		return
	}
	encoded, _ := json.Marshal(identity)
	writer.Header().Set("Content-Type", "application/json")
	writer.Header().Set("X-Paperboat-Protocol", ProtocolV1)
	_, _ = writer.Write(append(encoded, '\n'))
}

// Identity is GET /v1/local/identity.
func (c *Client) Identity(ctx context.Context) (LocalIdentity, error) {
	var identity LocalIdentity
	if err := c.getJSON(ctx, "/v1/local/identity", &identity); err != nil {
		return LocalIdentity{}, err
	}
	if identity.Validate() != nil {
		return LocalIdentity{}, ErrInvalidResponse
	}
	return identity, nil
}
