//go:build linux

package appcore

import (
	"archive/tar"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
)

const (
	teamHost    = `{"id":"mch_team","alias":"team-host","platform":"linux","state":"online","online":true,"in_team":true,"owner_team_id":"team_1","capabilities":{"file_receive":{"configured":true,"observed":true}}}`
	offlineHost = `{"id":"mch_off","alias":"laptop","platform":"darwin","state":"offline","online":false,"capabilities":{"file_receive":{"configured":true,"observed":true}}}`
	ownPhone    = `{"id":"machine_1","alias":"Zed","platform":"android","device_type":"phone","state":"online","online":true,"can_manage":true,"app":{"model":"Pixel 9","os_version":"16","app_version":"1.2","waiting_on":[]}}`
	otherPhone  = `{"id":"machine_2","alias":"Pixel","platform":"android","device_type":"phone","state":"offline","online":false,"last_seen_at":"2026-12-01T10:00:00Z","tags":["tag:pocket"],"app":{"waiting_on":[]}}`
	ownHost     = `{"id":"mch_1","environment_id":"env_1","alias":"nas","platform":"linux","state":"online","online":true,"installation_generation":1,"capabilities":{"file_receive":{"configured":true,"observed":true}}}`
)

// phoneServer answers a send to phone machine_2 with the account's machines, and records what the core asked for.
type phoneServer struct {
	mu       sync.Mutex
	machines string
	online   bool
	refuse   string // error code of the descriptor
	asked    []string
	body     map[string]any
}

func (p *phoneServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asked = append(p.asked, r.Method+" "+r.URL.Path)
	switch r.Method + " " + r.URL.Path {
	case "GET /v1/machines/machine_2":
		fmt.Fprintf(w, `{"data":{"id":"machine_2","alias":"Pixel","online":%t,"app":{"waiting_on":[]}}}`, p.online)
	case "GET /v1/machines":
		fmt.Fprintf(w, `{"data":{"items":[%s],"pagination":{"limit":200,"offset":0,"total":%d,"next_offset":null}}}`, p.machines, strings.Count(p.machines, `"alias"`))
	case "GET /v1/me/preferences":
		fmt.Fprint(w, `{"data":{"file_transfer_mode":"automatic"}}`)
	case "POST /v1/apps/machine_2/file-transfer-descriptor":
		_ = json.NewDecoder(r.Body).Decode(&p.body)
		if p.refuse != "" {
			refuse(w, http.StatusNotFound, p.refuse)
			return
		}
		descriptor := strings.Replace(boundDescriptor, `"destination_machine_id":"mch_1"`, `"destination_machine_id":"machine_2"`, 1)
		fmt.Fprint(w, `{"data":{"delivery_id":"delivery_1","environment_id":"env_1","machine_generation":1,"descriptor":`+descriptor+`}}`)
	default:
		fmt.Fprint(w, `{"data":{}}`)
	}
}

func (p *phoneServer) saw(request string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, a := range p.asked {
		if a == request {
			return true
		}
	}
	return false
}

// sendToPhone sends one file to machine_2 and returns the events, the delivery the batch was sent under and the machine dialed.
func sendToPhone(t *testing.T, server *phoneServer) (p *eventPlatform, delivery, dialed *string) {
	t.Helper()
	c, ap := apiCore(t, server.ServeHTTP)
	delivery, dialed = new(string), new(string)
	override(t, &prepareSendLease, func(_ context.Context, _ *session, info resolver.ConnectInfo, _ string) (tunnel.DirectTransferStreamOpener, error) {
		*dialed = info.MachineID
		return silentLease{}, nil
	})
	override(t, &sendBatch, func(_ context.Context, native *filetransfer.NativeClient, _, sessionID string, _ []filetransfer.Source) ([]string, error) {
		*delivery = sessionID
		if !native.Held {
			t.Error("the send would wait for a receipt the phone cannot give while it is closed")
		}
		return nil, nil
	})
	fd := detachedFD(t, "photo.jpg", "hello")
	transferID(t)(c.SendFilesToPhone("machine_2", fmt.Sprintf(`[{"fd":%d,"name":"photo.jpg","size":5}]`, fd)))
	return &ap.eventPlatform, delivery, dialed
}

// The files go to the account's own online machine, never a team's or an offline one, under the delivery the server
// names, and the machine is told to keep them. A closed phone's send says where they wait.
func TestSendToAPhoneWaitsOnTheAccountsOwnMachine(t *testing.T) {
	server := &phoneServer{machines: teamHost + "," + offlineHost + "," + ownHost}
	p, session, dialed := sendToPhone(t, server)
	done := waitTransfer(t, p, "done")
	if *session != "delivery_1" || *dialed != "mch_1" || server.body["source_machine_id"] != "mch_1" || server.body["file_count"] != float64(1) || server.body["declared_bytes"] != float64(5) {
		t.Fatalf("sent under %q to %q, asked %v", *session, *dialed, server.body)
	}
	if !server.saw("POST /v1/apps/machine_2/deliveries/delivery_1/held") {
		t.Fatal("the delivery was not kept: it would expire in minutes")
	}
	if msg, _ := done["message"].(string); done["appId"] != "machine_2" || done["path"] != nil || !strings.Contains(msg, "Waiting on nas. Open Paperboat on Pixel") {
		t.Fatalf("done = %v", done)
	}
}

// A picked folder goes to a phone as to a computer: one folder source, sized as its tar, which arrives as a folder.
func TestSendAFolderToAPhoneSendsItAsAFolder(t *testing.T) {
	server := &phoneServer{machines: ownHost, online: true}
	c, ap := apiCore(t, server.ServeHTTP)
	override(t, &prepareSendLease, func(context.Context, *session, resolver.ConnectInfo, string) (tunnel.DirectTransferStreamOpener, error) {
		return silentLease{}, nil
	})
	var size int64
	override(t, &sendBatch, func(_ context.Context, _ *filetransfer.NativeClient, _, _ string, sources []filetransfer.Source) ([]string, error) {
		if len(sources) != 1 || sources[0].Folder == nil || sources[0].Basename != "photos" {
			t.Errorf("sources = %+v", sources)
			return nil, nil
		}
		size = sources[0].Size
		if header, err := tar.NewReader(io.LimitReader(sources[0].Reader, size)).Next(); err != nil || header.Name != "a.txt" {
			t.Errorf("the folder's first entry = %v, %v", header, err)
		}
		return nil, nil
	})
	path := filepath.Join(t.TempDir(), "a.txt")
	if err := os.WriteFile(path, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal([]map[string]any{{"name": "photos", "folder": []map[string]any{{"path": "a.txt", "uri": path, "size": 5}}}})
	transferID(t)(c.SendFilesToPhone("machine_2", string(body)))
	done := waitTransfer(t, &ap.eventPlatform, "done")
	if done["name"] != "photos" || size == 0 || done["size"] != float64(size) || server.body["declared_bytes"] != float64(size) || server.body["file_count"] != float64(1) {
		t.Fatalf("done = %v, asked %v", done, server.body)
	}
}

func TestSendToAnOpenPhoneSaysNothingMore(t *testing.T) {
	p, _, _ := sendToPhone(t, &phoneServer{machines: ownHost, online: true})
	if done := waitTransfer(t, p, "done"); done["message"] != nil {
		t.Fatalf("done = %v", done)
	}
}

func TestSendToAPhoneFailures(t *testing.T) {
	for name, test := range map[string]struct {
		server *phoneServer
		want   string
	}{
		"no machine to hold them": {&phoneServer{machines: teamHost + "," + offlineHost}, "none is online"},
		"the phone signed out":    {&phoneServer{machines: ownHost, refuse: "not_found"}, "could not send to Pixel"},
	} {
		t.Run(name, func(t *testing.T) {
			p, _, dialed := sendToPhone(t, test.server)
			if msg, _ := waitTransfer(t, p, "failed")["message"].(string); !strings.Contains(msg, test.want) || *dialed != "" {
				t.Fatalf("failed = %q after dialing %q, want %q and no connection", msg, *dialed, test.want)
			}
		})
	}
}

func TestPhonesListLeavesThisPhoneOut(t *testing.T) {
	c, _ := apiCore(t, (&phoneServer{machines: ownPhone + "," + ownHost + "," + otherPhone}).ServeHTTP)
	phones, _ := call(t, c, "phones.list", "{}")["phones"].([]any)
	if len(phones) != 1 {
		t.Fatalf("phones = %v", phones)
	}
	if row := phones[0].(map[string]any); row["id"] != "machine_2" || row["name"] != "Pixel" || row["online"] != false || row["lastSeenAt"] != "2026-12-01T10:00:00Z" || fmt.Sprint(row["tags"]) != "[tag:pocket]" {
		t.Fatalf("phone = %v", row)
	}
}

// The machine list is the server's, in its order: phones are in it as phones, the own one marked, and give the VPN no
// name to answer.
func TestMachinesListHasThePhones(t *testing.T) {
	c, _ := apiCore(t, (&phoneServer{machines: ownHost + "," + ownPhone + "," + otherPhone}).ServeHTTP)
	rows, _ := call(t, c, "machines.list", "{}")["machines"].([]any)
	if len(rows) != 3 || rows[0].(map[string]any)["phone"] != nil {
		t.Fatalf("machines = %v", rows)
	}
	for i, want := range []struct {
		id  string
		own bool
	}{{"machine_1", true}, {"machine_2", false}} {
		row := rows[i+1].(map[string]any)
		phone, _ := row["phone"].(map[string]any)
		if row["id"] != want.id || phone["own"] != want.own || row["canTerminal"] != nil || row["dnsName"] != nil || !want.own && fmt.Sprint(row["tags"]) != "[tag:pocket]" {
			t.Fatalf("row %d = %v", i+1, row)
		}
	}
	if _, found := c.inventory.machineNamed("pixel"); found {
		t.Fatal("the VPN answers for a phone's name")
	}
}

func TestRenameAPhoneKeepsTheTypedName(t *testing.T) {
	var body map[string]any
	c, _ := apiCore(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch && r.URL.Path == "/v1/machines/machine_2" {
			_ = json.NewDecoder(r.Body).Decode(&body)
			fmt.Fprint(w, `{"data":{"id":"machine_2","alias":"Ada's Pixel","app":{"waiting_on":[]}}}`)
			return
		}
		fmt.Fprint(w, `{"data":{}}`)
	})
	saved := call(t, c, "machine.rename", `{"machineId":"machine_2","name":"Ada's Pixel","phone":true}`)
	if saved["name"] != "Ada's Pixel" || body["alias"] != "Ada's Pixel" {
		t.Fatalf("saved %v, sent %v", saved, body)
	}
}
