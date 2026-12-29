package server

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log"
	"net/http"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
)

// personRequest is a request the control plane passes on for the person this machine belongs to, who made it in the web
// console. Its single-use credential is bound to this machine, that person and the exact body.
type personRequest struct {
	authorizer AuthorizerFactory
	machineID  string
	capability string
	class      string
	maxBytes   int64
}

func (p personRequest) handler(serve func(http.ResponseWriter, *http.Request, []byte, auth.Claims)) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		reject := func(status int, stage string) {
			log.Printf("%s request rejected stage=%s status=%d", p.class, stage, status)
			writer.WriteHeader(status)
		}
		if request.Method != http.MethodPost {
			reject(http.StatusMethodNotAllowed, "method")
			return
		}
		body, err := io.ReadAll(io.LimitReader(request.Body, p.maxBytes+1))
		if err != nil || int64(len(body)) > p.maxBytes {
			reject(http.StatusRequestEntityTooLarge, "body_limit")
			return
		}
		token, ok := bearerToken(request.Header.Values("Authorization"))
		if !ok {
			reject(http.StatusUnauthorized, "bearer")
			return
		}
		authorizer, err := p.authorizer(token)
		if err != nil {
			reject(http.StatusUnauthorized, "authorizer")
			return
		}
		if closer, ok := authorizer.(interface{ CloseAuthorization() }); ok {
			defer closer.CloseAuthorization()
		}
		operation := request.Header.Get("X-Paperboat-Operation-Id")
		authorized, err := authorizer.Authorize(request.Context(), protocol.Frame{Type: "request", Version: protocol.ProtocolVersion, OperationID: operation, Capability: p.capability})
		if err != nil || authorized.MachineID != p.machineID {
			reject(http.StatusForbidden, "authorization")
			return
		}
		claims, ok := authorized.Value.(auth.Claims)
		digest := sha256.Sum256(body)
		if !ok || claims.CredentialClass != p.class || claims.MachineID != p.machineID || operation == "" || claims.OperationID != operation ||
			claims.AccountID == "" || claims.UserID != claims.AccountID || claims.ActorID != claims.AccountID || claims.Subject != claims.AccountID ||
			claims.IdempotencyKey == "" || claims.IdempotencyKey != request.Header.Get("Idempotency-Key") || claims.RequestHash != hex.EncodeToString(digest[:]) || claims.ExpiresAt <= 0 {
			reject(http.StatusForbidden, "claim_binding")
			return
		}
		serve(writer, request, body, claims)
	})
}
