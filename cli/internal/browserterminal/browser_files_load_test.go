//go:build load && linux

package browserterminal

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/shared/machinechannel"
)

// TestBrowserFilesMachine is the machine of tools/loadtest/browser-files.sh: a shell that echoes, an Inbox and file transfers, and the
// control address that stands for the server: it mints the page's tickets and admits them at the edge.
func TestBrowserFilesMachine(t *testing.T) {
	dir, address := os.Getenv("PAPERBOAT_DRAIN_DIR"), os.Getenv("PAPERBOAT_FILES_CONTROL")
	if dir == "" || address == "" {
		t.Skip("run by tools/loadtest/browser-files.sh")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 57*time.Minute)
	defer cancel()
	var edge drainEdge
	readJSONFile(t, ctx, filepath.Join(dir, "edge.json"), &edge)
	m := newDrainMachine(t, ctx, dir, edge)
	inboxPath := filepath.Join(m.root, "inbox")
	if err := os.MkdirAll(inboxPath, 0o700); err != nil {
		t.Fatal(err)
	}
	durable, err := store.Open(ctx, store.Config{Root: filepath.Join(m.root, "transfer-state")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = durable.Close() })
	root := func() (string, error) { return inboxPath, nil }
	transfers, err := filetransfer.New(filetransfer.Config{Root: filepath.Join(m.root, "transfers"), PublishRoot: root, LocalMachineID: drainMachineID, Store: durable})
	if err != nil {
		t.Fatal(err)
	}
	m.configure = func(config *server.DispatcherConfig) {
		config.FileTransfers, config.InboxPath = transfers, root
		// Signed in as nobody: files sent on go through the page.
		config.SendInboxFile = func(context.Context, string, string, string, string, string, func(int64)) error {
			return server.ErrInboxSendNotSignedIn
		}
	}
	m.capabilities = []string{"file-transfer.v1", machinechannel.Capability}
	m.start(t, ctx, 1)

	var mu sync.Mutex
	admissions, shells := map[string]map[string]any{}, map[string]session.Snapshot{}
	n := 0
	mux := http.NewServeMux()
	fail := func(w http.ResponseWriter, err error) bool {
		if err != nil {
			t.Log(err)
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
		return err != nil
	}
	reply := func(w http.ResponseWriter, value any) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		_ = json.NewEncoder(w).Encode(value)
	}
	mux.HandleFunc("/ticket", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		n++
		attachment, now := "attachment_load_"+strconv.Itoa(n), time.Now().UTC()
		claims := auth.Claims{Issuer: drainIssuer, Audience: "paperboat-machine", Subject: "user_drain", JTI: "jti_load_" + strconv.Itoa(n), IssuedAt: now.Add(-time.Minute).Unix(), ExpiresAt: now.Add(4 * time.Minute).Unix(), EnvironmentID: drainEnvironment, AccountID: "user_drain", UserID: "user_drain", MachineID: drainMachineID, BrowserAttachmentID: attachment, BrowserPublicKeySHA256: r.URL.Query().Get("key")}
		role, sessionID := "owner", ""
		terminal := func(shell session.Snapshot) {
			sessionID = shell.ID
			claims.CredentialClass, claims.Scope, claims.SessionID, claims.ExpectedGeneration, claims.PolicyGeneration = "browser_terminal_operation", []string{"terminal:operate"}, sessionID, int64(shell.Generation), 1
		}
		if r.URL.Query().Get("kind") == machinechannel.Role {
			role, claims.CredentialClass, claims.Scope = machinechannel.Role, machinechannel.CredentialClass, machinechannel.Scopes(true)
		} else if shell, ok := shells[r.URL.Query().Get("session")]; ok {
			terminal(shell) // a connection that was cut comes back to its shell
		} else {
			// Each terminal is a shell of its own that echoes what is typed.
			created, err := m.sessions.Create(ctx, session.CreateRequest{ID: "load" + strconv.Itoa(n), Name: "load" + strconv.Itoa(n), Command: pty.Command{Path: m.shell, Args: []string{"-c", "exec cat >/dev/null"}, CWD: m.root, Env: []string{"PATH=/usr/bin:/bin", "TERM=xterm"}, Dimensions: pty.Dimensions{Columns: 80, Rows: 24}}})
			if fail(w, err) {
				return
			}
			shells[created.ID] = created
			terminal(created)
		}
		header, _ := json.Marshal(map[string]string{"alg": "EdDSA", "kid": "drain-key", "typ": "paperboat-credential+jwt"})
		payload, err := json.Marshal(claims)
		if fail(w, err) {
			return
		}
		input := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload)
		raw := make([]byte, 32)
		_, _ = rand.Read(raw)
		ticket := base64.RawURLEncoding.EncodeToString(raw)
		hub := sessionID
		if hub == "" {
			hub = attachment
		}
		admissions[ticket] = map[string]any{"credential": input + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(m.signer, []byte(input))), "terminal_session_id": hub, "attachment_id": attachment, "counted": role == machinechannel.Role}
		keyID := accountRootKeyID(m.rootPublic)
		reply(w, map[string]any{"session_id": sessionID, "stream_url": edge.BrowserURL, "edge_node_id": edge.NodeID, "subprotocols": []string{websocketSubprotocol, "pb-ticket." + ticket}, "expires_at": now.Add(time.Minute), "role": role,
			"machine_id": drainMachineID, "owner_account_id": drainAccount, "root_key_id": keyID, "root_public_key": base64.RawURLEncoding.EncodeToString(m.rootPublic), "root_fingerprint": keyID[4:]})
	})
	mux.HandleFunc("/admit", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		admitted, ok := admissions[r.URL.Query().Get("ticket")]
		if !ok {
			http.Error(w, "unknown ticket", http.StatusForbidden)
			return
		}
		reply(w, admitted)
	})
	// A file of ?size= bytes to download.
	mux.HandleFunc("/file", func(w http.ResponseWriter, r *http.Request) {
		size, err := strconv.ParseInt(r.URL.Query().Get("size"), 10, 64)
		if fail(w, err) {
			return
		}
		name := "download-" + r.URL.Query().Get("size") + ".bin"
		file, err := os.Create(filepath.Join(inboxPath, name))
		if fail(w, err) {
			return
		}
		_, err = io.CopyN(file, rand.Reader, size)
		if fail(w, err) || fail(w, file.Close()) {
			return
		}
		id, err := inbox.FileID(inboxPath, name)
		if fail(w, err) {
			return
		}
		reply(w, map[string]string{"id": id})
	})
	done := make(chan struct{})
	mux.HandleFunc("/done", func(w http.ResponseWriter, _ *http.Request) { reply(w, true); close(done) })
	control := &http.Server{Addr: address, Handler: mux}
	go func() { _ = control.ListenAndServe() }()
	defer control.Close()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("the browser never finished")
	}
}
