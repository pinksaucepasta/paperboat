package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	irecording "github.com/pinksaucepasta/paperboat/cli/internal/recording"
	"github.com/pinksaucepasta/paperboat/shared/recording"
)

// pb recordings share makes a link whose secret opens this recording's key and name and never reaches the server, shows
// the same link again, changes who opens it without changing the link, and stops it.
func TestRecordingsShareMakesShowsChangesAndStopsALink(t *testing.T) {
	unlocked, team, viewerCopy := recordingKeyHolder(t)
	id := listedRecordingID(1)
	dataKey, err := irecording.NewDataKey()
	if err != nil {
		t.Fatal(err)
	}
	sealedKey, err := irecording.SealDataKey(team.Public, id, 1, dataKey)
	if err != nil {
		t.Fatal(err)
	}
	name, err := irecording.SealName(team.Public, id, 1, "deploy box")
	if err != nil {
		t.Fatal(err)
	}
	state := recording.ShareState{TeamID: "acme", KeyGeneration: 1, KeySealed: sealedKey.Bytes(), NameSealed: name, ViewerKey: recording.SealedKey{Generation: 1, Sealed: viewerCopy}}
	var created recording.ShareCreate
	var sent []byte
	version := "2"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sent = append(sent, body...)
		var out any
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/client-configuration":
			out = map[string]any{"version": version, "machines_url": "https://dashboard.example.test/machines", "console_url": "https://dashboard.example.test", "api_url": "https://api.example.test"}
		case "GET /v1/recordings/" + id + "/share":
			out = state
		case "POST /v1/recordings/" + id + "/share":
			if err := json.Unmarshal(body, &created); err != nil || !created.Valid() {
				t.Errorf("create = %s, %v", body, err)
			}
			ends := time.Now().Add(time.Duration(created.TTLSeconds) * time.Second)
			state.Share = &recording.Share{ID: "rsh_AAAAAAAAAAAAAAAAAAAAAA", AllowedEmails: created.AllowedEmails, SecretSealed: created.SecretSealed, ShareStatus: recording.ShareStatus{Audience: created.Audience, ExpiresAt: &ends}}
			out = state.Share
		case "PATCH /v1/recordings/" + id + "/share":
			var change recording.ShareUpdate
			if err := json.Unmarshal(body, &change); err != nil || change.TTLSeconds != nil {
				t.Errorf("change = %s, %v", body, err)
			}
			state.Share.Audience, state.Share.AllowedEmails = change.Audience, change.AllowedEmails
			out = state.Share
		case "DELETE /v1/recordings/" + id + "/share":
			state.Share = nil
			out = map[string]bool{"stopped": true}
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": out})
	}))
	t.Cleanup(server.Close)
	root := t.TempDir()
	configPath := filepath.Join(root, "config.json")
	writeTestProfile(t, root, configPath, server.URL)
	share := func(args ...string) (string, int) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := run(unlocked, append([]string{"--config", configPath, "recordings", "share"}, args...), &stdout, &stderr)
		return stdout.String() + stderr.String(), code
	}

	if out, code := share(id); code == 0 || !strings.Contains(out, "--allow EMAIL") || state.Share != nil {
		t.Fatalf("sharing with nobody named = %d %s", code, out)
	}
	if out, code := share(id, "--public"); code == 0 || !strings.Contains(out, "the console's address could not be read") || state.Share != nil {
		t.Fatalf("a failed step is not named = %d %s", code, out)
	}
	version = "1"
	out, code := share(id, "--allow", "ana@example.test,bo@example.test")
	if code != 0 {
		t.Fatalf("share = %d %s", code, out)
	}
	link, rest, _ := strings.Cut(out, "\n")
	encoded, ok := strings.CutPrefix(link, "https://dashboard.example.test/r/rsh_AAAAAAAAAAAAAAAAAAAAAA#")
	secret, err := base64.RawURLEncoding.DecodeString(encoded)
	if !ok || err != nil || created.TTLSeconds != int64(defaultShareTTL/time.Second) || !strings.Contains(rest, "Who can open it: ana@example.test, bo@example.test, after signing in\n") {
		t.Fatalf("share = %s", out)
	}
	if got, err := irecording.OpenShareName(secret, id, 1, created.NameSealed); err != nil || got != "deploy box" {
		t.Fatalf("the page's name = %q, %v", got, err)
	}
	if _, err := irecording.NewShareReader(secret, id, 1, created.KeySealed); err != nil {
		t.Fatalf("the link does not open the recording: %v", err)
	}
	if out, code := share(id); code != 0 || !strings.HasPrefix(out, link+"\n") {
		t.Fatalf("the link again = %d %s", code, out)
	}
	if out, code := share(id, "--remove", "bo@example.test", "--allow", "*@partner.example.test"); code != 0 || !strings.HasPrefix(out, link+"\n") || !slices.Equal(state.Share.AllowedEmails, []string{"ana@example.test", "*@partner.example.test"}) {
		t.Fatalf("changing the list = %d %s %v", code, out, state.Share.AllowedEmails)
	}
	if out, code := share(id, "--public"); code != 0 || state.Share.Audience != recording.SharePublic || !strings.Contains(out, "anyone with the link") {
		t.Fatalf("opening it to anyone = %d %s", code, out)
	}
	if out, code := share(id, "--team"); code != 0 || !strings.HasPrefix(out, link+"\n") || state.Share.Audience != recording.ShareTeam || !strings.Contains(out, "members of its team") {
		t.Fatalf("opening it to the team = %d %s", code, out)
	}
	state.TeamID = "personal:acc_1"
	if out, code := share(id, "--team"); code == 0 || !strings.Contains(out, "not a team's") {
		t.Fatalf("a personal recording for a team = %d %s", code, out)
	}
	state.TeamID = "acme"
	if out, code := share("stop", id); code != 0 || state.Share != nil || !strings.Contains(out, "no longer opens") {
		t.Fatalf("stop = %d %s", code, out)
	}
	if bytes.Contains(sent, []byte(encoded)) || bytes.Contains(sent, []byte(base64.StdEncoding.EncodeToString(secret))) || bytes.Contains(sent, []byte("deploy box")) {
		t.Fatal("the server was sent the link's secret or the name")
	}
	for _, bad := range [][]string{{id, "--ttl", "1m"}, {"rec_1"}, {id, "--allow", "nobody"}} {
		if out, code := share(bad...); code == 0 {
			t.Fatalf("%v = %s", bad, out)
		}
	}
}
