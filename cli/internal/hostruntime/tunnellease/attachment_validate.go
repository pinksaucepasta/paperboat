package tunnellease

import (
	"bytes"

	"github.com/pinksaucepasta/paperboat/shared/carriertunnel"

	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/base64url"
)

// edgeTunnelEndpoint reports whether value is an edge carrier tunnel entry (scheme wss); one that
// carriertunnel.ParseURL refuses for the edge target is an invalid admission.
func edgeTunnelEndpoint(value string) (bool, error) {
	parsed, err := url.Parse(value)
	if err != nil || !strings.EqualFold(parsed.Scheme, "wss") {
		return false, nil
	}
	if _, target, err := carriertunnel.ParseURL(value); err != nil || target != carriertunnel.TargetEdge {
		return true, fmt.Errorf("%w: invalid edge carrier tunnel endpoint", ErrAttachmentBinding)
	}
	return true, nil
}

// validMachineIdentityPublicKey and machineIdentityThumbprint mirror the
// carrierauth server contract. The binding uses the raw Ed25519 public
// key hash (rather than the local identity store's RFC 7638 key thumbprint)
// because the edge uses the same bytes to bind the mTLS peer.
func validMachineIdentityPublicKey(value string) bool {
	if value == "" {
		return false
	}
	decoded, err := base64url.Decode(value)
	return err == nil && len(decoded) == ed25519.PublicKeySize && base64.RawURLEncoding.EncodeToString(decoded) == value
}

func machineIdentityThumbprint(publicKey string) string {
	decoded, err := base64.RawURLEncoding.DecodeString(publicKey)
	if err != nil || len(decoded) != ed25519.PublicKeySize {
		return ""
	}
	digest := sha256.Sum256(decoded)
	return "sha256:" + base64.RawURLEncoding.EncodeToString(digest[:])
}

func rejectAttachmentDuplicateFields(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	var walk func() error
	walk = func() error {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		delimiter, isDelimiter := token.(json.Delim)
		if !isDelimiter {
			return nil
		}
		switch delimiter {
		case '{':
			seen := make(map[string]struct{})
			for decoder.More() {
				keyToken, err := decoder.Token()
				if err != nil {
					return err
				}
				key, ok := keyToken.(string)
				if !ok {
					return ErrAttachmentClientInvalid
				}
				if _, exists := seen[key]; exists {
					return errors.New("duplicate field")
				}
				seen[key] = struct{}{}
				if err := walk(); err != nil {
					return err
				}
			}
			_, err = decoder.Token()
			return err
		case '[':
			for decoder.More() {
				if err := walk(); err != nil {
					return err
				}
			}
			_, err = decoder.Token()
			return err
		default:
			return ErrAttachmentClientInvalid
		}
	}
	if err := walk(); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return ErrAttachmentClientInvalid
	}
	return nil
}
