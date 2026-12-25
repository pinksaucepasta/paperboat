// Package inboxtest gives a test's Inbox folder a known key, so the test can name file ids itself.
package inboxtest

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

var key = bytes.Repeat([]byte{7}, 32)

// Key puts the known key into the Inbox folder root, and returns root.
func Key(t testing.TB, root string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, ".paperboat-ids.key"), key, 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

// FileID is the id of a path in an Inbox folder that has the known key.
func FileID(path string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(path))
	return hex.EncodeToString(mac.Sum(nil)[:8])
}
