package installation

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
)

// PageKey is what the console or admin panel of machine id signs its visitors' addresses with: a key of its own, made from the
// installation's, so that it ends with the machine and the others keep theirs. Empty without the installation's key.
func PageKey(key, id string) string {
	if key == "" {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte("paperboat page key|" + id))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
