package enrollment

import (
	"net/http"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
)

// RuntimeIdentityFile and IdentityKeyFile are the names of the machine identity documents in the runtime
// state root (statedir.RuntimeDir()).
const (
	RuntimeIdentityFile = "runtime-identity.json"
	IdentityKeyFile     = "machine-identity.json"
)

// SignedRequest is what a machine request carries: the server-signed identity, the detached proof and the
// machine the identity names.
type SignedRequest struct {
	Credential string
	Proof      []byte
	MachineID  string
}

// SignFromDocuments signs one machine request from the bytes of the two identity documents. The root
// service uses it (recipe ENV): it reads the files itself with its own owner and link checks and never
// creates, renews or rewrites them (the host child owns them), so it cannot use ProofSource or TokenSource.
// An expired credential is refused: the host child renews it.
func SignFromDocuments(keyDocument, runtimeDocument []byte, now time.Time, operationID, method, path string, body []byte) (SignedRequest, error) {
	if now.IsZero() || len(runtimeDocument) > 32<<10 || len(operationID) < 8 || len(operationID) > 128 || method != http.MethodPost || len(path) < 4 || path[:4] != "/v1/" || len(body) > 1<<20 {
		return SignedRequest{}, ErrInvalid
	}
	var value RuntimeIdentity
	if err := decodeResponseJSON(runtimeDocument, &value); err != nil {
		return SignedRequest{}, ErrInvalid
	}
	if !validRuntimeIdentity(value, now, 0) {
		return SignedRequest{}, ErrInvalid
	}
	key, err := identity.ParseKeyDocument(keyDocument)
	if err != nil {
		return SignedRequest{}, ErrInvalid
	}
	proof, err := signHelperProof(key, value, now.UTC(), operationID, method, path, body)
	if err != nil {
		return SignedRequest{}, err
	}
	return SignedRequest{Credential: value.Credential, Proof: proof, MachineID: value.MachineID}, nil
}
