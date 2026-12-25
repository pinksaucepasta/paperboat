package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/shared/clientcaps"
	"github.com/spf13/cobra"
)

// The client-enforced caps (terminals, attachments, temporary tunnel targets per machine; recipe; tunnel route
// rules; list paging) are owned by the server (server/internal/limits) and served at clientcaps.Path.
// Every command applies the cached copy; a missing or stale copy is refreshed in the background so a
// command never waits on it, and an older server that has no endpoint leaves the built-in values.
const clientCapsFresh = time.Hour

func clientCapsCachePath(updatePolicyCache string) string {
	if updatePolicyCache == "" {
		return ""
	}
	return strings.TrimSuffix(updatePolicyCache, filepath.Ext(updatePolicyCache)) + "-client-caps.json"
}

func applyClientCaps(command *cobra.Command) {
	if updatePolicyDependenciesOf(command.Context()).distribution != "official" {
		return
	}
	policyCache, _, issuer, ok := cliUpdatePolicyCacheFor(command)
	path := clientCapsCachePath(policyCache)
	if !ok || path == "" {
		return
	}
	caps, fresh := readClientCaps(path)
	clientcaps.Set(caps)
	if !fresh {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = refreshClientCaps(ctx, issuer, path)
		}()
	}
}

// readClientCaps returns the cached caps merged over the built-in values, and whether the copy is fresh.
func readClientCaps(path string) (clientcaps.Caps, bool) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > clientcaps.MaxResponseBytes {
		return clientcaps.Default(), false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return clientcaps.Default(), false
	}
	return clientcaps.Decode(data), time.Since(info.ModTime()) < clientCapsFresh
}

func refreshClientCaps(ctx context.Context, issuer, path string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, issuer+clientcaps.Path, nil)
	if err != nil {
		return err
	}
	client := &http.Client{Transport: directTransport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return errors.New("client caps unavailable") // an older server: keep the built-in values
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, clientcaps.MaxResponseBytes+1))
	if err != nil || len(body) > clientcaps.MaxResponseBytes || json.Unmarshal(body, &envelope) != nil || len(envelope.Data) == 0 {
		return errors.New("invalid client caps")
	}
	caps := clientcaps.Decode(envelope.Data)
	data, err := json.Marshal(caps)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return atomicfile.Write(path, data, atomicfile.Options{Mode: 0600, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid()})
}
