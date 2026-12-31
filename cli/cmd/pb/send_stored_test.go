package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	helperconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/storedmanifest"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem/hybridkemtest"
	wire "github.com/pinksaucepasta/paperboat/shared/storedfiles"
	"github.com/pinksaucepasta/paperboat/shared/teambucket"
)

// The command must reach the stored flow for an offline machine, seal the key to
// every recipient machine and return after upload without polling for acceptance.
func TestSendOfflineStoresCiphertextForEveryRecipientMachine(t *testing.T) {
	_, configPath := localDaemonReadinessTestConfig(t, true)
	t.Setenv("PAPERBOAT_TERMINAL_SESSION_ID", "")
	plaintext := []byte("private offline file bytes that must never enter the bucket as plaintext")
	file := filepath.Join(filepath.Dir(configPath), "offline.bin")
	if err := os.WriteFile(file, plaintext, 0o600); err != nil {
		t.Fatal(err)
	}
	firstKey, err := hybridkemtest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	secondKey, err := hybridkemtest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	viewerVault, err := hybridkemtest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	var grants struct {
		Grants []api.StoredManifestGrant `json:"grants"`
	}
	var mu sync.Mutex
	var request api.TeamInboxRequest
	var metadata wire.Metadata
	var uploaded []byte
	acknowledged := false
	modeCalls := 0
	var prepareBodies []string
	bucket := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method != http.MethodPut || r.Header.Get("X-Signed-Upload") != "required" {
			t.Error("missing signed upload method or header")
			w.WriteHeader(400)
			return
		}
		var readErr error
		uploaded, readErr = io.ReadAll(r.Body)
		if readErr != nil {
			t.Error(readErr)
			w.WriteHeader(500)
			return
		}
		if len(metadata.Parts) != 1 || r.ContentLength != metadata.Parts[0].Bytes {
			t.Error("upload length differs from presigned part")
			w.WriteHeader(400)
			return
		}
		w.WriteHeader(200)
	}))
	defer bucket.Close()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/v1/machines":
			machine := api.UserMachine{ID: "machine_destination", Alias: "offline-recipient", Platform: "linux", State: "offline", Online: false, Capabilities: api.MachineCapabilities{FileReceive: api.MachineCapability{Configured: true, Observed: false}}}
			writeAPIData(t, w, map[string]any{"items": []api.UserMachine{machine}, "pagination": api.Pagination{Limit: 200, Total: 1}})
		case r.URL.Path == "/v1/team-inbox/send-mode":
			// The first answer is stale: the machine changed hands before the prepare call.
			modeCalls++
			writeAPIData(t, w, api.TeamInboxSendMode{Own: modeCalls == 1, HostKeys: map[string][]byte{"machine_destination": firstKey.Public}})
		case r.URL.Path == "/v1/sends/prepare":
			body, err := io.ReadAll(r.Body)
			request = api.TeamInboxRequest{}
			if err != nil || json.Unmarshal(body, &request) != nil {
				t.Errorf("prepare body: %v", err)
				w.WriteHeader(400)
				return
			}
			prepareBodies = append(prepareBodies, string(body))
			if len(request.SealedManifest) == 0 {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "send_mode_changed"}})
				return
			}
			sum := sha256.Sum256(request.SealedManifest)
			request.ManifestDigest = hex.EncodeToString(sum[:])
			request.Status, request.TeamID, request.Stored = "pending", "team_1", true
			writeAPIData(t, w, api.SendPrepareResponse{Request: request})
		case strings.HasSuffix(r.URL.Path, "/stored/recipients"):
			writeAPIData(t, w, map[string]any{"recipients": []wire.Recipient{{MachineID: "machine_destination", HostPublic: firstKey.Public}, {MachineID: "machine_other", HostPublic: secondKey.Public}}})
		case strings.HasSuffix(r.URL.Path, "/stored/metadata"):
			if err := json.NewDecoder(r.Body).Decode(&metadata); err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			writeAPIData(t, w, map[string]bool{"stored": true})
		case strings.HasSuffix(r.URL.Path, "/stored/viewers"):
			writeAPIData(t, w, map[string]any{"viewers": []api.StoredManifestViewer{{AccountID: "account_recipient", SharingPublicKey: viewerVault.Public}}})
		case strings.HasSuffix(r.URL.Path, "/stored/manifest-grants"):
			if len(metadata.Parts) == 0 || json.NewDecoder(r.Body).Decode(&grants) != nil {
				t.Error("manifest grant came before the stored metadata or was malformed")
				w.WriteHeader(400)
				return
			}
			writeAPIData(t, w, map[string]int{"granted": len(grants.Grants)})
		case strings.HasSuffix(r.URL.Path, "/stored/upload-urls"):
			writeAPIData(t, w, wire.URLs{URLs: []teambucket.Authority{{URL: bucket.URL + "/encrypted", Headers: map[string]string{"X-Signed-Upload": "required"}}}})
		case strings.HasSuffix(r.URL.Path, "/stored/uploaded"):
			acknowledged = true
			writeAPIData(t, w, map[string]bool{"uploaded": true})
		default:
			t.Errorf("offline send reached unexpected endpoint %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer backend.Close()
	writeTestProfile(t, filepath.Dir(configPath), configPath, backend.URL)
	state, err := identity.Open(identity.Config{StateRoot: helperconfig.RuntimeRoot()})
	if err != nil {
		t.Fatal(err)
	}
	registration, err := state.Registration()
	if err != nil {
		t.Fatal(err)
	}
	registration.ServerURL = backend.URL
	if err := state.SaveRegistration(registration); err != nil {
		t.Fatal(err)
	}
	daemon, _ := localDaemonReadinessServer(t)
	daemonCtx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- daemon.Run(daemonCtx) }()
	defer stopLocalDaemonReadinessServer(t, cancel, done)
	paths, err := hostDependenciesOf(t.Context()).daemonPaths()
	if err != nil {
		t.Fatal(err)
	}
	waitForCommandSocket(t, paths.SocketPath)
	command := newRootCommand()
	var out, stderr bytes.Buffer
	command.SetOut(&out)
	command.SetErr(&stderr)
	command.SetArgs([]string{"--config", configPath, "--no-customization", "send", file, "--to", "offline-recipient", "--json"})
	commandCtx, finish := context.WithTimeout(t.Context(), 10*time.Second)
	defer finish()
	if err := command.ExecuteContext(commandCtx); err != nil {
		t.Fatalf("offline send: %v (%s)", err, stderr.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if !acknowledged || len(uploaded) == 0 || bytes.Contains(uploaded, plaintext) {
		t.Fatal("stored upload was unacknowledged, empty or plaintext")
	}
	sum := sha256.Sum256(uploaded)
	if len(metadata.Parts) != 1 || metadata.Parts[0].SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatal("uploaded bytes do not match immutable part manifest")
	}
	if !bytes.Equal(metadata.WriterPublic, state.Current().Public()) || len(metadata.SealedKeys) != 2 {
		t.Fatal("file key was not signed by this machine and sealed to both recipient machines")
	}
	if modeCalls != 2 || len(prepareBodies) != 2 || strings.Contains(prepareBodies[0], "offline.bin") || strings.Contains(prepareBodies[0], "sealed_") {
		t.Fatalf("a changed send mode was not asked again and retried once: %d mode calls, %d prepares", modeCalls, len(prepareBodies))
	}
	if stored := prepareBodies[1]; strings.Contains(stored, `"files"`) || strings.Contains(stored, "offline.bin") || request.FileCount != 1 || request.TotalBytes != int64(len(plaintext)) {
		t.Fatalf("stored prepare leaked the file list or lost the totals: %s", stored)
	}
	var sealed struct {
		Keys   map[string][]byte `json:"sealed_keys"`
		Writer []byte            `json:"writer_public"`
	}
	if err := json.Unmarshal([]byte(prepareBodies[1]), &sealed); err != nil || len(sealed.Keys) != 1 || !bytes.Equal(sealed.Writer, state.Current().Public()) {
		t.Fatalf("the list's key was not sealed by this machine for the receiving one: %s (%v)", prepareBodies[1], err)
	}
	listKey, err := environmente2ee.OpenStoredFileKey(t.Context(), sealed.Keys["machine_destination"], sealed.Writer, firstKey.Private, request.RequestID, request.ManifestDigest, "machine_destination")
	if err != nil {
		t.Fatalf("receiving machine cannot open the list's key: %v", err)
	}
	defer clear(listKey)
	var firstOpened []byte
	for machine, key := range map[string]hybridkemtest.Key{"machine_destination": firstKey, "machine_other": secondKey} {
		opened, err := environmente2ee.OpenStoredFileKey(t.Context(), metadata.SealedKeys[machine], state.Current().Public(), key.Private, request.RequestID, request.ManifestDigest, machine)
		if err != nil {
			t.Fatalf("open %s file key: %v", machine, err)
		}
		if firstOpened == nil {
			firstOpened = opened
			defer clear(firstOpened)
		} else {
			if !bytes.Equal(firstOpened, opened) {
				t.Fatal("recipients received different file keys")
			}
			clear(opened)
		}
	}
	if !bytes.Equal(listKey, firstOpened) {
		t.Fatal("the list and the stored parts use different keys")
	}
	files, err := storedmanifest.OpenManifest(request.RequestID, request.ManifestDigest, request.SealedManifest, firstOpened)
	if err != nil || len(files) != 1 || files[0].Basename != "offline.bin" || files[0].Size != int64(len(plaintext)) {
		t.Fatalf("recipient cannot open the sealed file list: %+v, %v", files, err)
	}
	// The viewer's vault gets Km only: it opens the names, never the content key.
	if len(grants.Grants) != 1 || grants.Grants[0].AccountID != "account_recipient" {
		t.Fatalf("manifest grant missing for the vault viewer: %+v", grants.Grants)
	}
	km, err := environmente2ee.OpenStoredManifestGrant(t.Context(), grants.Grants[0].Sealed, state.Current().Public(), viewerVault.Private, request.RequestID, request.ManifestDigest, "account_recipient")
	if err != nil || bytes.Equal(km, firstOpened) {
		t.Fatalf("vault viewer grant: %v (content key leaked: %t)", err, bytes.Equal(km, firstOpened))
	}
	if named, err := storedmanifest.OpenManifestWithKey(request.RequestID, request.ManifestDigest, request.SealedManifest, km); err != nil || len(named) != 1 || named[0].Basename != "offline.bin" {
		t.Fatalf("vault viewer cannot read the names: %+v, %v", named, err)
	}
	var result struct {
		OK   bool `json:"ok"`
		Data struct {
			RequestID string `json:"request_id"`
			Stored    bool   `json:"stored"`
			Uploaded  bool   `json:"uploaded"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil || !result.OK || !result.Data.Stored || !result.Data.Uploaded || result.Data.RequestID != request.RequestID {
		t.Fatalf("stored receipt: %s (%v)", out.String(), err)
	}
	if strings.Contains(out.String(), bucket.URL) {
		t.Fatal("receipt exposed a presigned address")
	}
}

func TestStoredSendUploadErrorKeepsSignedAddressPrivate(t *testing.T) {
	_, _ = localDaemonReadinessTestConfig(t, true)
	host, err := hybridkemtest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	bucket := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "/redirect?upload-secret=private")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	defer bucket.Close()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/recipients"):
			writeAPIData(t, w, map[string]any{"recipients": []wire.Recipient{{MachineID: "machine_destination", HostPublic: host.Public}}})
		case strings.HasSuffix(r.URL.Path, "/metadata"):
			writeAPIData(t, w, map[string]bool{"stored": true})
		case strings.HasSuffix(r.URL.Path, "/viewers"):
			writeAPIData(t, w, map[string]any{"viewers": []api.StoredManifestViewer{}})
		case strings.HasSuffix(r.URL.Path, "/upload-urls"):
			writeAPIData(t, w, wire.URLs{URLs: []teambucket.Authority{{URL: bucket.URL + "/ciphertext?upload-secret=private"}}})
		default:
			t.Error("failed upload was marked uploaded")
			w.WriteHeader(500)
		}
	}))
	defer backend.Close()
	content := []byte("file bytes")
	hash := sha256.Sum256(content)
	request := api.TeamInboxRequest{RequestID: "request_1", ManifestDigest: strings.Repeat("ab", 32), Stored: true}
	client := api.New(backend.URL, config.Credential{AccessToken: "test-access", ExpiresAt: time.Now().Add(time.Hour)}, backend.Client())
	err = sendStoredFiles(t.Context(), &cobra.Command{}, client, request, []filetransfer.Source{{Basename: "file.bin", Size: int64(len(content)), SHA256: hash, Reader: bytes.NewReader(content)}}, bytes.Repeat([]byte{3}, 32), api.UserMachine{Alias: "recipient"}, true, nil)
	if err == nil || !strings.Contains(err.Error(), "upload stored file part 1") || strings.Contains(err.Error(), "upload-secret") || strings.Contains(err.Error(), bucket.URL) {
		t.Fatalf("upload error lost the step or exposed the signed address: %v", err)
	}
}

// An upload whose team's SSO sign-in runs out waits, says what to do, and goes on after the sign-in.
func TestStoredSendGoesOnAfterTheSSOSignIn(t *testing.T) {
	_, _ = localDaemonReadinessTestConfig(t, true)
	host, err := hybridkemtest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	puts, refused := 0, map[string]int{}
	bucket := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { puts++ }))
	defer bucket.Close()
	due := func(w http.ResponseWriter, path string) bool {
		if refused[path]++; refused[path] > 2 {
			return false
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":{"code":"team_sso_required","message":"sign in","details":{"team_id":"acme"}}}`)
		return true
	}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch action := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]; action {
		case "recipients":
			writeAPIData(t, w, map[string]any{"recipients": []wire.Recipient{{MachineID: "machine_destination", HostPublic: host.Public}}})
		case "metadata":
			writeAPIData(t, w, map[string]bool{"stored": true})
		case "viewers":
			writeAPIData(t, w, map[string]any{"viewers": []api.StoredManifestViewer{}})
		case "upload-urls":
			if !due(w, action) {
				writeAPIData(t, w, wire.URLs{URLs: []teambucket.Authority{{URL: bucket.URL + "/ciphertext"}}})
			}
		case "uploaded":
			if !due(w, action) {
				if refused[action] == 3 { // its answer is lost on the way
					panic(http.ErrAbortHandler)
				}
				writeAPIData(t, w, map[string]bool{"uploaded": true})
			}
		}
	}))
	defer backend.Close()
	content := []byte("file bytes")
	client := api.New(backend.URL, config.Credential{AccessToken: "test-access", ExpiresAt: time.Now().Add(time.Hour)}, backend.Client())
	var out, stderr bytes.Buffer
	command := &cobra.Command{}
	command.SetOut(&out)
	command.SetErr(&stderr)
	ctx := withTimings(t.Context(), func(timings *commandTimings) { timings.sendQueuePoll = time.Millisecond })
	err = sendStoredFiles(ctx, command, client, api.TeamInboxRequest{RequestID: "request_1", ManifestDigest: strings.Repeat("ab", 32), Stored: true},
		[]filetransfer.Source{{Basename: "file.bin", Size: int64(len(content)), SHA256: sha256.Sum256(content), Reader: bytes.NewReader(content)}}, bytes.Repeat([]byte{3}, 32), api.UserMachine{Alias: "recipient"}, false, nil)
	if err != nil || puts != 1 || !strings.Contains(out.String(), "waiting for recipient to accept") || !strings.Contains(stderr.String(), "`pb switch acme`") {
		t.Fatalf("%v after %d uploads\n%s%s", err, puts, out.String(), stderr.String())
	}
}

// An upload that a change of the server's file storage cut goes again from its first part.
func TestStoredSendStartsAgainAfterAStorageChange(t *testing.T) {
	_, _ = localDaemonReadinessTestConfig(t, true)
	host, err := hybridkemtest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	puts, reports := 0, 0
	bucket := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { puts++ }))
	defer bucket.Close()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:] {
		case "recipients":
			writeAPIData(t, w, map[string]any{"recipients": []wire.Recipient{{MachineID: "machine_destination", HostPublic: host.Public}}})
		case "metadata":
			writeAPIData(t, w, map[string]bool{"stored": true})
		case "viewers":
			writeAPIData(t, w, map[string]any{"viewers": []api.StoredManifestViewer{}})
		case "upload-urls":
			writeAPIData(t, w, wire.URLs{URLs: []teambucket.Authority{{URL: bucket.URL + "/ciphertext"}}})
		case "uploaded":
			if reports++; reports == 1 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusConflict)
				_, _ = io.WriteString(w, `{"error":{"code":"`+teambucket.CodeRestart+`","message":"changed"}}`)
				return
			}
			writeAPIData(t, w, map[string]bool{"uploaded": true})
		}
	}))
	defer backend.Close()
	content := []byte("file bytes")
	client := api.New(backend.URL, config.Credential{AccessToken: "test-access", ExpiresAt: time.Now().Add(time.Hour)}, backend.Client())
	command := &cobra.Command{}
	command.SetOut(io.Discard)
	command.SetErr(io.Discard)
	err = sendStoredFiles(t.Context(), command, client, api.TeamInboxRequest{RequestID: "request_1", ManifestDigest: strings.Repeat("ab", 32), Stored: true},
		[]filetransfer.Source{{Basename: "file.bin", Size: int64(len(content)), SHA256: sha256.Sum256(content), Reader: bytes.NewReader(content)}}, bytes.Repeat([]byte{3}, 32), api.UserMachine{Alias: "recipient"}, false, nil)
	if err != nil || puts != 2 || reports != 2 {
		t.Fatalf("%v after %d uploads and %d reports", err, puts, reports)
	}
}

// A server that keeps saying so ends the send after a few uploads, with its own words.
func TestStoredSendGivesUpWhenTheStorageKeepsChanging(t *testing.T) {
	_, _ = localDaemonReadinessTestConfig(t, true)
	host, err := hybridkemtest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	asked := 0
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:] {
		case "recipients":
			writeAPIData(t, w, map[string]any{"recipients": []wire.Recipient{{MachineID: "machine_destination", HostPublic: host.Public}}})
		case "metadata":
			writeAPIData(t, w, map[string]bool{"stored": true})
		case "viewers":
			writeAPIData(t, w, map[string]any{"viewers": []api.StoredManifestViewer{}})
		case "upload-urls":
			asked++
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"error":{"code":"`+teambucket.CodeRestart+`","message":"Send the files again."}}`)
		}
	}))
	defer backend.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	content := []byte("file bytes")
	client := api.New(backend.URL, config.Credential{AccessToken: "test-access", ExpiresAt: time.Now().Add(time.Hour)}, backend.Client())
	command := &cobra.Command{}
	command.SetOut(io.Discard)
	command.SetErr(io.Discard)
	err = sendStoredFiles(ctx, command, client, api.TeamInboxRequest{RequestID: "request_1", ManifestDigest: strings.Repeat("ab", 32), Stored: true},
		[]filetransfer.Source{{Basename: "file.bin", Size: int64(len(content)), SHA256: sha256.Sum256(content), Reader: bytes.NewReader(content)}}, bytes.Repeat([]byte{3}, 32), api.UserMachine{Alias: "recipient"}, false, nil)
	if !storageChanged(err) || asked != 1+maximumStorageRestarts {
		t.Fatalf("%v after %d tries", err, asked)
	}
}

// A send to a teammate names no file to the server; one to an own machine says only how many and how large.
func TestPrepareSendSendsNoFileNames(t *testing.T) {
	_, _ = localDaemonReadinessTestConfig(t, true)
	host, err := hybridkemtest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	var raw []byte
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ = io.ReadAll(r.Body)
		body = nil
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Error(err)
		}
		var in api.TeamInboxRequest
		_ = json.Unmarshal(raw, &in)
		if in.SealedManifest != nil {
			sum := sha256.Sum256(in.SealedManifest)
			in.ManifestDigest = hex.EncodeToString(sum[:])
		}
		writeAPIData(t, w, api.SendPrepareResponse{Request: in})
	}))
	defer backend.Close()
	client := api.New(backend.URL, config.Credential{AccessToken: "test-access", ExpiresAt: time.Now().Add(time.Hour)}, backend.Client())
	files := []api.TeamInboxFile{{Basename: "private-name.pdf", Size: 5, SHA256: strings.Repeat("ab", 32)}}
	in := api.SendPrepareRequest{DestinationMachineID: "machine_destination", SourceMachineID: "machine_source", RequestID: "request_1", OperationID: "operation_1", BatchID: "batch_1", ExpiresAt: time.Now().Add(time.Minute)}
	for _, own := range []bool{false, true} {
		mode := make(chan sendModeAnswer, 1)
		mode <- sendModeAnswer{TeamInboxSendMode: api.TeamInboxSendMode{Own: own, HostKeys: map[string][]byte{"machine_destination": host.Public}}}
		_, list, err := prepareSend(t.Context(), client, in, files, mode)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "private-name") || strings.Contains(string(raw), files[0].SHA256) || body["files"] != nil || body["file_count"] != float64(1) || body["total_bytes"] != float64(5) {
			t.Fatalf("own %v: prepare body %s", own, raw)
		}
		if sealed := body["sealed_manifest"] != nil && body["sealed_keys"] != nil; sealed == own || (list.sealed != nil) == own {
			t.Fatalf("own %v: prepare body %s", own, raw)
		}
		if own && (body["sealed_manifest"] != nil || body["writer_public"] != nil) {
			t.Fatalf("an own machine got a list: %s", raw)
		}
	}
}
