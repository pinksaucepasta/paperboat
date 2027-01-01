package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"

	"github.com/spf13/cobra"
)

// serviceFake answers the machine list and the Services endpoints by method and path; each route answers
// the queued replies in order (the last one repeats) and records the JSON body it received.
type serviceFake struct {
	mu       sync.Mutex
	replies  map[string][]policyReply
	requests map[string][]map[string]any
}

const machineListJSON = `{"data":{"items":[{"id":"m_1","alias":"homelab","state":"online","ownership":"owned","permissions":[],"can_manage":true,"can_maintain":true,"in_team":false,"environment_id":"e_1"}],"pagination":{"limit":200,"offset":0,"total":1,"next_offset":null}}}`

func newServiceFake(t *testing.T) (*serviceFake, string) {
	t.Helper()
	fake := &serviceFake{replies: map[string][]policyReply{}, requests: map[string][]map[string]any{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		var body map[string]any
		if data, _ := io.ReadAll(r.Body); len(data) > 0 {
			_ = json.Unmarshal(data, &body)
		}
		fake.mu.Lock()
		defer fake.mu.Unlock()
		fake.requests[key] = append(fake.requests[key], body)
		queue := fake.replies[key]
		if len(queue) == 0 {
			t.Errorf("unexpected request %s", key)
			http.Error(w, `{"error":{"code":"not_found"}}`, http.StatusNotFound)
			return
		}
		reply := queue[0]
		if len(queue) > 1 {
			fake.replies[key] = queue[1:]
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(reply.status)
		_, _ = io.WriteString(w, reply.body)
	}))
	t.Cleanup(server.Close)
	fake.on("GET /v1/machines", 200, machineListJSON)
	return fake, server.URL
}

func (f *serviceFake) on(key string, status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replies[key] = append(f.replies[key], policyReply{status, body})
}

func (f *serviceFake) sent(key string) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests[key]
}

func runServiceCLI(t *testing.T, serverURL string, args ...string) (int, string, string) {
	t.Helper()
	return runServiceCLIIn(context.Background(), t, serverURL, args...)
}

func runServiceCLIIn(ctx context.Context, t *testing.T, serverURL string, args ...string) (int, string, string) {
	t.Helper()
	root := t.TempDir()
	configPath := filepath.Join(root, "config.json")
	writeTestProfile(t, root, configPath, serverURL)
	var stdout, stderr bytes.Buffer
	code := run(ctx, append([]string{"--config", configPath}, args...), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// sshEndingsConfig is the client configuration `pb service publish` reads the shown ssh ending from.
const sshEndingsConfig = `{"data":{"version":"1","machines_url":"https://console.example.test/machines","local_access_base_domain":"example.test","ssh_endings":["box-example.test","example.test"]}}`

const nasService = `{"id":"svc_1","machine_id":"m_1","machine_alias":"homelab","name":"nas","names":["nas.homelab"],"fqdn":"nas.homelab.example.test","kind":"host","scope":"machine","target":"192.168.1.20","ports":[22,80],"address":"127.100.128.7","created_by":{"id":"u_1","display_name":"Ana"},"created_at":"2026-12-15T10:00:00Z","can_manage":true,"can_maintain":true,"reachable_by_you":true}`

func TestParseServiceTarget(t *testing.T) {
	for _, tc := range []struct{ in, kind, target string }{
		{"3000", "port", ""},
		{"192.168.1.20", "host", "192.168.1.20"},
		{"::ffff:192.168.1.20", "host", "192.168.1.20"},
		{"NAS.Corp.Example.test.", "host", "nas.corp.example.test"},
		{"192.168.1.77/24", "subnet", "192.168.1.0/24"},
		{"fd00:1::/48", "subnet", "fd00:1::/48"},
	} {
		got, err := parseServiceTarget(tc.in)
		if err != nil || got.kind != tc.kind || got.target != tc.target {
			t.Errorf("%q = %+v, %v; want %s %s", tc.in, got, err, tc.kind, tc.target)
		}
	}
	for _, bad := range []string{"0", "65536", "printer", "printer.local", "nas.lan", "a..b.test", "-x.example.test", "10.0.0.0/33", "fe80::1%eth0", "x/24", ""} {
		if got, err := parseServiceTarget(bad); err == nil {
			t.Errorf("%q should be refused, got %+v", bad, got)
		}
	}
}

func TestCanonicalPorts(t *testing.T) {
	for in, want := range map[string]string{
		"80": "80", "443,80,22": "22,80,443", "8000-8100, 22,80,81": "22,80-81,8000-8100",
		"1-10,5-20,21": "1-21", "80,80": "80", "7-7": "7",
	} {
		if got, err := canonicalPorts(in); err != nil || got != want {
			t.Errorf("%q = %q, %v; want %q", in, got, err, want)
		}
	}
	var many []string
	for i := 0; i <= wire.MaxPortRanges; i++ {
		many = append(many, strconv.Itoa(100+2*i))
	}
	for _, bad := range []string{"", "0", "65536", "9-3", "a", "22,,80", "1-", "all", "ALL", strings.Join(many, ",")} {
		if got, err := canonicalPorts(bad); err == nil {
			t.Errorf("%q should be refused, got %q", bad, got)
		}
	}
	if got, err := canonicalPorts(strings.Join(many[:wire.MaxPortRanges], ",")); err != nil || strings.Count(got, ",") != wire.MaxPortRanges-1 {
		t.Errorf("%d ranges are allowed: %q %v", wire.MaxPortRanges, got, err)
	}
	for _, tc := range []struct {
		set  string
		port int
		in   bool
	}{{"", 9, false}, {"22,80-81", 81, true}, {"22,80-81", 82, false}, {"22", 22, true}} {
		if wire.HasPort(tc.set, tc.port) != tc.in {
			t.Errorf("HasPort(%q, %d) != %v", tc.set, tc.port, tc.in)
		}
	}
}

func TestDefaultServiceName(t *testing.T) {
	host := func(target string) serviceTarget { return serviceTarget{kind: "host", target: target} }
	for _, tc := range []struct {
		t     serviceTarget
		hints []string
		want  string
	}{
		{host("192.168.1.20"), nil, "host-20"},
		{host("192.168.1.20"), []string{"Living-Room TV.local."}, "living-room-tv"},
		{host("192.168.1.20"), []string{"", "123", "-- ", "printer.local"}, "printer"},
		{host("fd00::1f"), nil, "host-1f"},
		{host("nas.corp.example.test"), nil, "nas"},
		{serviceTarget{kind: "subnet", target: "192.168.1.0/24"}, nil, "net-192-168-1-0-24"},
		{serviceTarget{kind: "subnet", target: "fd00:1::/48"}, nil, "net-fd00-1-48"},
		{host("192.168.1.20"), []string{strings.Repeat("a", 80)}, strings.Repeat("a", 63)},
	} {
		if got := defaultServiceName(tc.t, tc.hints); got != tc.want {
			t.Errorf("%+v %v = %q, want %q", tc.t, tc.hints, got, tc.want)
		}
	}
}

func TestServicePublishHostPrintsAddressAndCommands(t *testing.T) {
	fake, url := newServiceFake(t)
	fake.on("GET /v1/machines/m_1/discovered", 200, `{"data":{"state":"done","warm":false,"requested_at":"2026-12-15T10:00:00Z","items":[{"ip":"192.168.1.20","names":["nas.local."],"sources":["mdns"],"mdns_services":[],"last_seen":"2026-12-15T10:00:00Z"}]}}`)
	fake.on("POST /v1/services", 200, `{"data":`+nasService+`}`)
	fake.on("GET /v1/client-configuration", 200, sshEndingsConfig)
	code, out, errOut := runServiceCLI(t, url, "service", "publish", "homelab", "192.168.1.20", "--ports", "80,22")
	if code != 0 {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
	for _, want := range []string{"nas.homelab.example.test", "192.168.1.20 (ports 22,80)", "Address: 127.100.128.7", "ssh user@127.100.128.7", "open http://127.100.128.7:80", "Browser: https://nas.homelab.example.test\nBy name, over ssh: ssh user@nas.homelab.box-example.test\n", "Only you can reach it until an access rule allows others"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	sent := fake.sent("POST /v1/services")
	if len(sent) != 1 || sent[0]["machine_id"] != "m_1" || sent[0]["kind"] != "host" || sent[0]["target"] != "192.168.1.20" || fmt.Sprint(sent[0]["ports"]) != "[22 80]" || sent[0]["name"] != "nas" || sent[0]["port"] != nil || sent[0]["scope"] != nil {
		t.Fatalf("publish body = %v", sent)
	}
}

func TestServicePublishPortAndSubnetBodies(t *testing.T) {
	fake, url := newServiceFake(t)
	fake.on("POST /v1/services", 200, `{"data":{"id":"svc_2","machine_id":"m_1","machine_alias":"homelab","name":"app","names":["app","app.homelab"],"fqdn":"app.homelab.example.test","kind":"port","scope":"top_level","port":3000,"created_by":{"id":"u_1","display_name":"Ana"},"created_at":"2026-12-15T10:00:00Z"}}`)
	fake.on("POST /v1/services", 200, `{"data":{"id":"svc_3","machine_id":"m_1","machine_alias":"homelab","name":"net-10-1-0-0-16","names":["net-10-1-0-0-16.homelab"],"fqdn":"net-10-1-0-0-16.homelab.example.test","kind":"subnet","scope":"machine","target":"10.1.0.0/16","ports":[],"created_by":{"id":"u_1","display_name":"Ana"},"created_at":"2026-12-15T10:00:00Z"}}`)
	if code, out, errOut := runServiceCLI(t, url, "service", "publish", "homelab", "3000", "--name", "app", "--scope", "top-level"); code != 0 || !strings.Contains(out, "port 3000") || !strings.Contains(out, "Open https://app.homelab.example.test") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
	if code, out, errOut := runServiceCLI(t, url, "service", "publish", "homelab", "10.1.2.3/16", "--json"); code != 0 || !strings.Contains(out, `"kind": "subnet"`) {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
	sent := fake.sent("POST /v1/services")
	if len(sent) != 2 || sent[0]["kind"] != "port" || sent[0]["port"] != float64(3000) || sent[0]["scope"] != "top_level" || sent[0]["target"] != nil || sent[0]["ports"] != nil {
		t.Fatalf("port body = %v", sent)
	}
	if sent[1]["kind"] != "subnet" || sent[1]["target"] != "10.1.0.0/16" || sent[1]["ports"] != nil || sent[1]["name"] != "net-10-1-0-0-16" {
		t.Fatalf("subnet body (default name, canonical CIDR, ports default all) = %v", sent[1])
	}
}

// Without --scope the server names a host; its short name is then what every command shows and takes.
func TestAHostWithoutAMachineInItsName(t *testing.T) {
	fake, url := newServiceFake(t)
	fake.on("GET /v1/client-configuration", 200, sshEndingsConfig)
	short := strings.NewReplacer("nas.homelab.", "nas.", `"names":[`, `"names":["nas",`, `"scope":"machine"`, `"scope":"top_level"`).Replace(nasService)
	fake.on("POST /v1/services", 200, `{"data":`+short+`}`)
	fake.on("GET /v1/client-configuration", 200, sshEndingsConfig)
	fake.on("POST /v1/services", 200, `{"data":`+nasService+`}`)
	if code, out, errOut := runServiceCLI(t, url, "service", "publish", "homelab", "192.168.1.20", "--name", "nas"); code != 0 || !strings.Contains(out, "(ports 22,80): nas.\n") || !strings.Contains(out, "Browser: https://nas.example.test\n") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
	if code, out, errOut := runServiceCLI(t, url, "service", "publish", "homelab", "192.168.1.20", "--name", "nas", "--scope", "machine"); code != 0 || !strings.Contains(out, ": nas.homelab.\n") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
	if sent := fake.sent("POST /v1/services"); sent[0]["scope"] != nil || sent[1]["scope"] != "machine" {
		t.Fatalf("scopes sent: %v", sent)
	}
	fake.on("GET /v1/services", 200, `{"data":{"items":[`+short+`]}}`)
	fake.on("DELETE /v1/services/svc_1", 200, `{"data":{}}`)
	fake.on("DELETE /v1/services/svc_1", 200, `{"data":{}}`)
	if code, out, errOut := runServiceCLI(t, url, "service", "unpublish", "nas.homelab"); code != 0 || !strings.Contains(out, "Unpublished nas.example.test") {
		t.Fatalf("by its other name: code=%d out=%s err=%s", code, out, errOut)
	}
	if code, out, errOut := runServiceCLI(t, url, "service", "unpublish", "nas"); code != 0 || !strings.Contains(out, "Unpublished nas.example.test") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
}

// --on names a published host by any of its names or its address, or an address in a published subnet.
func TestAnAppOnAnotherDevice(t *testing.T) {
	const subnet = `{"id":"svc_2","machine_id":"m_1","machine_alias":"homelab","name":"lan","names":["lan.homelab"],"kind":"subnet","scope":"machine","target":"10.1.0.0/24"}`
	for on, want := range map[string][2]any{"nas": {"svc_1", nil}, "nas.homelab": {"svc_1", nil}, "192.168.1.20": {"svc_1", nil}, "10.1.0.7": {"svc_2", "10.1.0.7"}} {
		fake, url := newServiceFake(t)
		fake.on("GET /v1/services", 200, `{"data":{"items":[`+nasService+`,`+subnet+`]}}`)
		fake.on("POST /v1/services", 200, `{"data":{"id":"svc_3","machine_id":"m_1","machine_alias":"homelab","name":"lanapp","names":["lanapp.nas","lanapp.nas.homelab"],"fqdn":"lanapp.nas.example.test","kind":"host_port","scope":"machine","target":"192.168.1.20","port":8000,"created_by":{"id":"u_1","display_name":"Ana"},"created_at":"2026-12-15T10:00:00Z"}}`)
		code, out, errOut := runServiceCLI(t, url, "service", "publish", "homelab", "8000", "--name", "lanapp", "--on", on)
		if code != 0 || !strings.Contains(out, "Published port 8000 of 192.168.1.20: lanapp.nas.") || !strings.Contains(out, "Open https://lanapp.nas.example.test") {
			t.Errorf("--on %s: code=%d out=%s err=%s", on, code, out, errOut)
		}
		if sent := fake.sent("POST /v1/services"); len(sent) != 1 || sent[0]["kind"] != "host_port" || sent[0]["on"] != want[0] || sent[0]["target"] != want[1] || sent[0]["port"] != float64(8000) || sent[0]["scope"] != nil {
			t.Errorf("--on %s sent %v", on, sent)
		}
	}
	fake, url := newServiceFake(t)
	fake.on("GET /v1/services", 200, `{"data":{"items":[`+nasService+`,`+subnet+`]}}`)
	if code, _, errOut := runServiceCLI(t, url, "service", "publish", "homelab", "8000", "--name", "lanapp", "--on", "10.2.0.7"); code == 0 || !strings.Contains(errOut, "publish it first") {
		t.Errorf("a device nothing publishes: code=%d err=%s", code, errOut)
	}
}

func TestServicePublishRefusesBadInputBeforeCallingTheServer(t *testing.T) {
	_, url := newServiceFake(t) // any request fails the test: no route is queued but the machine list
	for name, args := range map[string][]string{
		"port needs a name":           {"service", "publish", "homelab", "3000"},
		"ports on a port":             {"service", "publish", "homelab", "3000", "--name", "app", "--ports", "80"},
		"on a device for a host":      {"service", "publish", "homelab", "192.168.1.20", "--on", "nas"},
		"every machine on a device":   {"service", "publish", "homelab", "3000", "--name", "app", "--on", "nas", "--scope", "all-machines"},
		"every machine for a host":    {"service", "publish", "homelab", "192.168.1.20", "--scope", "all-machines"},
		"a short name for a subnet":   {"service", "publish", "homelab", "192.168.1.0/24", "--scope", "top-level"},
		"unknown scope":               {"service", "publish", "homelab", "3000", "--name", "a", "--scope", "world"},
		"bad port set":                {"service", "publish", "homelab", "192.168.1.20", "--ports", "22,x"},
		"mdns target":                 {"service", "publish", "homelab", "printer.local"},
		"missing target":              {"service", "publish", "homelab"},
		"port beyond the valid range": {"service", "publish", "homelab", "70000", "--name", "a"},
	} {
		if code, out, errOut := runServiceCLI(t, url, args...); code == 0 || out != "" || errOut == "" {
			t.Errorf("%s: code=%d out=%q err=%q", name, code, out, errOut)
		}
	}
}

// 403, 409 and 422 are said in the server's words, which name the holder or the rule, plus the code.
func TestServicePublishRefusalsKeepTheServersWords(t *testing.T) {
	for _, tc := range []struct {
		status        int
		code, message string
	}{
		{403, "publish_denied", "publishing is denied on homelab by the policy rule /rules/2"},
		{409, "name_taken", "nas is already the printer on homelab, published by Ana"},
		{409, "name_is_machine", "nas is a machine name"},
		{422, "target_refused", "169.254.169.254 is a metadata address"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			fake, url := newServiceFake(t)
			fake.on("POST /v1/services", tc.status, `{"error":{"code":"`+tc.code+`","message":"`+tc.message+`"}}`)
			code, out, errOut := runServiceCLI(t, url, "service", "publish", "homelab", "192.168.1.20", "--name", "nas")
			if code == 0 || !strings.Contains(out+errOut, tc.message) || !strings.Contains(out+errOut, tc.code) {
				t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
			}
		})
	}
}

func TestServiceListRenameUnpublishResolveByNameOrID(t *testing.T) {
	fake, url := newServiceFake(t)
	list := `{"data":{"items":[` + nasService + `,` + strings.NewReplacer("svc_1", "svc_9", `"nas"`, `"cam"`, "nas.homelab", "cam.homelab", `"reachable_by_you":true`, `"reachable_by_you":false`).Replace(nasService) + `]}}`
	for i := 0; i < 4; i++ {
		fake.on("GET /v1/services", 200, list)
	}
	code, out, errOut := runServiceCLI(t, url, "service", "ls")
	if code != 0 || !strings.Contains(out, "nas.homelab ") || !strings.Contains(out, "127.100.128.7") || !strings.Contains(out, "no access yet") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
	fake.on("PATCH /v1/services/svc_1", 200, `{"data":`+strings.ReplaceAll(nasService, `nas.homelab`, `files.homelab`)+`}`)
	if code, out, errOut = runServiceCLI(t, url, "service", "rename", "nas.homelab", "files"); code != 0 || !strings.Contains(out, "Renamed nas.homelab.example.test to files.homelab.example.test") {
		t.Fatalf("rename code=%d out=%s err=%s", code, out, errOut)
	}
	if got := fake.sent("PATCH /v1/services/svc_1"); len(got) != 1 || got[0]["name"] != "files" {
		t.Fatalf("rename body = %v", got)
	}
	fake.on("DELETE /v1/services/svc_9", 204, ``)
	if code, out, errOut = runServiceCLI(t, url, "service", "unpublish", "svc_9"); code != 0 || !strings.Contains(out, "Unpublished cam.homelab.example.test") {
		t.Fatalf("unpublish code=%d out=%s err=%s", code, out, errOut)
	}
	if code, _, errOut = runServiceCLI(t, url, "service", "unpublish", "missing.homelab"); code == 0 || !strings.Contains(errOut, "pb service ls") {
		t.Fatalf("unknown service: code=%d err=%s", code, errOut)
	}
	if got := fake.sent("DELETE /v1/services/svc_1"); len(got) != 0 {
		t.Fatalf("a wrong name deleted something: %v", got)
	}
}

func TestWakeMapsMissingMACToWhatToDo(t *testing.T) {
	fake, url := newServiceFake(t)
	fake.on("GET /v1/services", 200, `{"data":{"items":[`+nasService+`]}}`)
	fake.on("POST /v1/services/svc_1/wake", 409, `{"error":{"code":"no_mac","message":"no mac"}}`)
	code, _, errOut := runServiceCLI(t, url, "wake", "nas.homelab")
	if code == 0 || !strings.Contains(errOut, "Turn nas on once so homelab can learn how to wake it.") {
		t.Fatalf("code=%d err=%s", code, errOut)
	}
	fake, url = newServiceFake(t)
	fake.on("GET /v1/services", 200, `{"data":{"items":[`+nasService+`]}}`)
	fake.on("POST /v1/services/svc_1/wake", 409, `{"error":{"code":"machine_offline","message":"offline"}}`)
	if code, _, errOut = runServiceCLI(t, url, "wake", "nas.homelab"); code == 0 || !strings.Contains(errOut, "homelab is offline, so nas can't be reached or woken.") {
		t.Fatalf("offline: code=%d err=%s", code, errOut)
	}
	fake, url = newServiceFake(t)
	fake.on("GET /v1/services", 200, `{"data":{"items":[`+nasService+`]}}`)
	fake.on("POST /v1/services/svc_1/wake", 202, `{"data":{}}`)
	if code, out, errOut := runServiceCLI(t, url, "wake", "svc_1"); code != 0 || !strings.Contains(out, "wake-up packet") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestDiscoverWaitsForTheScanAndPrintsPublishHints(t *testing.T) {
	fake, url := newServiceFake(t)
	fake.on("POST /v1/machines/m_1/discover", 202, `{"data":{"state":"pending"}}`)
	fake.on("GET /v1/machines/m_1/discovered", 200, `{"data":{"state":"pending","warm":true,"items":[]}}`)
	fake.on("GET /v1/machines/m_1/discovered", 200, `{"data":{"state":"done","warm":true,"requested_at":"2026-12-15T10:00:00Z","finished_at":"2026-12-15T10:00:05Z","items":[
		{"ip":"192.168.1.20","mac":"aa:bb:cc:dd:ee:ff","vendor":"Acme","name":"NAS Office","names":["nas"],"sources":["arp","mdns"],"mdns_services":[{"type":"_ssh._tcp","port":22},{"type":"_http._tcp","port":80}],"last_seen":"2026-12-15T10:00:04Z"},
		{"ip":"192.168.1.31","name":"Network device","names":[],"sources":["arp"],"mdns_services":[],"last_seen":"2026-12-15T10:00:04Z"},
		{"ip":"192.168.1.40","name":"tv","names":["tv"],"sources":["mdns"],"mdns_services":[],"published_service_id":"svc_1","last_seen":"2026-12-15T10:00:04Z"}]}}`)
	code, out, errOut := runServiceCLIIn(withDiscover(2*time.Second, time.Millisecond), t, url, "discover", "homelab")
	if code != 0 {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
	for _, want := range []string{"pb service publish homelab 192.168.1.20 --name nas --ports 22,80", "pb service publish homelab 192.168.1.31 --name host-31", "already published", "aa:bb:cc:dd:ee:ff Acme", "NAS Office", "Network device"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if got := fake.sent("POST /v1/machines/m_1/discover"); len(got) != 1 || got[0]["warm"] != true {
		t.Fatalf("discover body = %v", got)
	}
	if got := fake.sent("GET /v1/machines/m_1/discovered"); len(got) != 2 {
		t.Fatalf("polled %d times, want 2", len(got))
	}
}

// Nothing found: what was tried and what to do next, not a table header above nothing.
func TestDiscoverSaysWhatItTriedWhenItFoundNothing(t *testing.T) {
	fake, url := newServiceFake(t)
	fake.on("POST /v1/machines/m_1/discover", 202, `{"data":{"state":"pending"}}`)
	fake.on("GET /v1/machines/m_1/discovered", 200, `{"data":{"state":"done","warm":false,"items":[]}}`)
	code, out, errOut := runServiceCLIIn(withDiscover(2*time.Second, time.Millisecond), t, url, "discover", "homelab")
	if code != 0 || strings.Contains(out, "ADDRESS") || !strings.Contains(out, "greeted the addresses near it") || !strings.Contains(out, "pb service publish homelab <address>") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestDiscoverTimeoutAndFailureSayWhatToDo(t *testing.T) {
	fake, url := newServiceFake(t)
	fake.on("POST /v1/machines/m_1/discover", 202, `{"data":{"state":"pending"}}`)
	fake.on("GET /v1/machines/m_1/discovered", 200, `{"data":{"state":"pending","warm":false,"items":[]}}`)
	code, out, errOut := runServiceCLIIn(withDiscover(60*time.Millisecond, 5*time.Millisecond), t, url, "discover", "homelab", "--json")
	if errOut += out; code == 0 || !strings.Contains(errOut, "did not finish scanning") || !strings.Contains(errOut, "pb discover homelab again") {
		t.Fatalf("timeout: code=%d err=%s", code, errOut)
	}

	fake, url = newServiceFake(t)
	fake.on("POST /v1/machines/m_1/discover", 202, `{"data":{"state":"pending"}}`)
	fake.on("GET /v1/machines/m_1/discovered", 200, `{"data":{"state":"failed","warm":false,"error":"no network interface","items":[]}}`)
	if code, _, errOut = runServiceCLIIn(withDiscover(2*time.Second, time.Millisecond), t, url, "discover", "homelab"); code == 0 || !strings.Contains(errOut, "no network interface") || !strings.Contains(errOut, "pb discover") {
		t.Fatalf("failure: code=%d err=%s", code, errOut)
	}

	fake, url = newServiceFake(t)
	fake.on("POST /v1/machines/m_1/discover", 429, `{"error":{"code":"rate_limited","message":"one scan per 30 s"}}`)
	if code, _, errOut = runServiceCLIIn(withDiscover(2*time.Second, time.Millisecond), t, url, "discover", "homelab"); code == 0 || !strings.Contains(errOut, "too many requests") {
		t.Fatalf("rate limit: code=%d err=%s", code, errOut)
	}
}

func TestExitOfferAndStop(t *testing.T) {
	fake, url := newServiceFake(t)
	fake.on("PUT /v1/machines/m_1/exit-node", 200, `{"data":{"offered":true}}`)
	fake.on("PUT /v1/machines/m_1/exit-node", 200, `{"data":{"offered":false}}`)
	if code, out, errOut := runServiceCLI(t, url, "exit", "offer", "homelab"); code != 0 || !strings.Contains(out, "homelab is offered as an exit node") {
		t.Fatalf("offer code=%d out=%s err=%s", code, out, errOut)
	}
	if code, out, errOut := runServiceCLI(t, url, "exit", "stop", "homelab"); code != 0 || !strings.Contains(out, "no longer offered") {
		t.Fatalf("stop code=%d out=%s err=%s", code, out, errOut)
	}
	if got := fake.sent("PUT /v1/machines/m_1/exit-node"); len(got) != 2 || got[0]["offered"] != true || got[1]["offered"] != false {
		t.Fatalf("bodies = %v", got)
	}
}

// pb service holds only the Services commands (the signed-in account's, in the selected workspace); taking this
// machine online or offline is pb daemon (administrator, local): sudo and --workspace treat them apart.
func TestServicesAreTheAccountsAndDaemonIsTheMachines(t *testing.T) {
	root := newRootCommand()
	find := func(path ...string) *cobra.Command {
		command, _, err := root.Find(path)
		if err != nil || command.Name() != path[len(path)-1] {
			t.Fatalf("pb %s: %v", strings.Join(path, " "), err)
		}
		return command
	}
	for _, path := range []string{"publish", "ls", "hosts", "rename", "unpublish", "ports add", "ports remove"} {
		command := find(append([]string{"service"}, strings.Fields(path)...)...)
		if adminCommand(command, nil) || workspaceIndependentCommand(command) || daemonLifecycle(command) {
			t.Errorf("pb service %s is not the account's", path)
		}
	}
	for _, name := range []string{"start", "stop", "restart", "status"} {
		if command := find("daemon", name); !adminCommand(command, nil) || !workspaceIndependentCommand(command) || !daemonLifecycle(command) {
			t.Errorf("pb daemon %s is not the machine's", name)
		}
		for _, command := range find("service").Commands() {
			if command.Name() == name {
				t.Errorf("pb service %s is still there", name)
			}
		}
	}
	if got := processComponent([]string{"daemon", "stop"}); got != "pb" {
		t.Errorf("pb daemon stop reports as %s", got)
	}
}

// A new host is checked for common ports by its machine: pb waits for it (up to 10 s), prints what was found,
// and with no ports says what to do. pb service ports add/remove change the list.
func TestServicePublishWaitsForThePortCheckAndSaysWhenThereAreNoPorts(t *testing.T) {
	checking := strings.Replace(nasService, `"ports":[22,80]`, `"ports":[],"ports_checking":true`, 1)
	found := strings.Replace(nasService, `"ports":[22,80]`, `"ports":[22,5000]`, 1)
	fake, url := newServiceFake(t)
	fake.on("GET /v1/machines/m_1/discovered", 200, `{"data":{"state":"done","warm":false,"items":[]}}`)
	fake.on("POST /v1/services", 200, `{"data":`+checking+`}`)
	fake.on("GET /v1/services", 200, `{"data":{"items":[`+checking+`]}}`)
	fake.on("GET /v1/services", 200, `{"data":{"items":[`+found+`]}}`)
	fake.on("GET /v1/client-configuration", 200, sshEndingsConfig)
	code, out, errOut := runServiceCLIIn(withPortCheck(2*time.Second, time.Millisecond), t, url, "service", "publish", "homelab", "192.168.1.20", "--name", "nas")
	if code != 0 || !strings.Contains(out, "ports 22,5000") || !strings.Contains(out, "ssh user@127.100.128.7") || !strings.Contains(errOut, "Checking ports") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
	if got := fake.sent("POST /v1/services"); got[0]["ports"] != nil {
		t.Fatalf("no --ports sends none (never all): %v", got[0])
	}

	empty := strings.Replace(nasService, `"ports":[22,80]`, `"ports":[]`, 1)
	fake, url = newServiceFake(t)
	fake.on("GET /v1/machines/m_1/discovered", 200, `{"data":{"state":"done","warm":false,"items":[]}}`)
	fake.on("POST /v1/services", 200, `{"data":`+strings.Replace(empty, `"ports":[]`, `"ports":[],"ports_checking":true`, 1)+`}`)
	fake.on("GET /v1/services", 200, `{"data":{"items":[`+empty+`]}}`)
	code, out, errOut = runServiceCLIIn(withPortCheck(2*time.Second, time.Millisecond), t, url, "service", "publish", "homelab", "192.168.1.20", "--name", "nas")
	if code != 0 || !strings.Contains(out, "No open port found. Add the one it uses: pb service ports add nas.homelab <port>\n") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}

	// the check outlasting the wait is said, not hidden
	fake, url = newServiceFake(t)
	fake.on("GET /v1/machines/m_1/discovered", 200, `{"data":{"state":"done","warm":false,"items":[]}}`)
	fake.on("POST /v1/services", 200, `{"data":`+checking+`}`)
	fake.on("GET /v1/services", 200, `{"data":{"items":[`+checking+`]}}`)
	if code, out, errOut = runServiceCLIIn(withPortCheck(30*time.Millisecond, 5*time.Millisecond), t, url, "service", "publish", "homelab", "192.168.1.20", "--name", "nas"); code != 0 || !strings.Contains(out, "Still checking its ports") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestServicePortsAddRemoveAndListShowsNoneYet(t *testing.T) {
	fake, url := newServiceFake(t)
	empty := strings.Replace(nasService, `"ports":[22,80]`, `"ports":[]`, 1)
	for i := 0; i < 5; i++ {
		fake.on("GET /v1/services", 200, `{"data":{"items":[`+empty+`]}}`)
	}
	fake.on("PATCH /v1/services/svc_1", 200, `{"data":`+strings.Replace(nasService, `"ports":[22,80]`, `"ports":[5000,8080]`, 1)+`}`)
	fake.on("PATCH /v1/services/svc_1", 200, `{"data":`+strings.Replace(nasService, `"ports":[22,80]`, `"ports":[5000]`, 1)+`}`)
	if code, out, errOut := runServiceCLI(t, url, "service", "ls"); code != 0 || !strings.Contains(out, "none yet") {
		t.Fatalf("ls code=%d out=%s err=%s", code, out, errOut)
	}
	if code, out, errOut := runServiceCLI(t, url, "service", "ports", "add", "nas.homelab", "8080", "5000"); code != 0 || !strings.Contains(out, "nas.homelab ports: 5000,8080.") {
		t.Fatalf("add code=%d out=%s err=%s", code, out, errOut)
	}
	if code, _, errOut := runServiceCLI(t, url, "service", "ports", "remove", "svc_1", "8080"); code != 0 {
		t.Fatalf("remove code=%d err=%s", code, errOut)
	}
	sent := fake.sent("PATCH /v1/services/svc_1")
	if len(sent) != 2 || fmt.Sprint(sent[0]["add_ports"]) != "[5000 8080]" || sent[0]["remove_ports"] != nil || fmt.Sprint(sent[1]["remove_ports"]) != "[8080]" || sent[1]["add_ports"] != nil {
		t.Fatalf("bodies = %v", sent)
	}
	for _, bad := range [][]string{{"add", "nas.homelab", "0"}, {"add", "nas.homelab", "70000"}, {"add", "nas.homelab", "x"}, {"add", "nas.homelab"}, {"remove", "nas.homelab", "all"}} {
		if code, out, _ := runServiceCLI(t, url, append([]string{"service", "ports"}, bad...)...); code == 0 || out != "" {
			t.Errorf("%v should be refused (code %d)", bad, code)
		}
	}
	if got := fake.sent("PATCH /v1/services/svc_1"); len(got) != 2 {
		t.Fatalf("a refused argument reached the server: %v", got)
	}
}

// A subnet's hosts are listed with the address each one has here; naming an address gives that host one.
func TestServiceHostsListsAndAdds(t *testing.T) {
	fake, url := newServiceFake(t)
	fake.on("GET /v1/services", 200, `{"data":{"items":[`+nasService+`,{"id":"svc_2","machine_id":"m_1","machine_alias":"homelab","name":"office","names":["office.homelab"],"fqdn":"office.homelab.example.test","kind":"subnet","scope":"machine","target":"192.168.1.0/24","host_count":1,"reachable_by_you":true}]}}`)
	fake.on("GET /v1/services/svc_2/hosts", 200, `{"data":{"items":[{"ip":"192.168.1.50","address":"127.100.128.9","ports":[22],"name":"camera","ports_checking":false}],"total":1,"pagination":{"limit":200,"offset":0,"total":1,"next_offset":null}}}`)
	if code, out, errOut := runServiceCLI(t, url, "service", "hosts", "office.homelab"); code != 0 || !strings.Contains(out, "127.100.128.9  192.168.1.50  camera  22") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
	fake.on("POST /v1/services/svc_2/hosts", 200, `{"data":{"ip":"192.168.1.51","address":"127.100.128.10","ports":[],"ports_checking":true}}`)
	if code, out, errOut := runServiceCLI(t, url, "service", "hosts", "office.homelab", "192.168.1.51"); code != 0 || !strings.Contains(out, "127.100.128.10  192.168.1.51") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
	if got := fake.sent("POST /v1/services/svc_2/hosts"); len(got) != 1 || got[0]["ip"] != "192.168.1.51" {
		t.Fatalf("body = %v", got)
	}
	if code, _, errOut := runServiceCLI(t, url, "service", "hosts", "nas.homelab"); code == 0 || !strings.Contains(errOut, "not a subnet") {
		t.Fatalf("a host is no subnet: code=%d err=%s", code, errOut)
	}
}

func withDiscover(wait, poll time.Duration) context.Context {
	return withTimings(context.Background(), func(timings *commandTimings) {
		timings.discoverWait, timings.discoverPollInitial, timings.discoverPollMaximum = wait, poll, poll
	})
}

func withPortCheck(wait, poll time.Duration) context.Context {
	return withTimings(context.Background(), func(timings *commandTimings) { timings.portCheckWait, timings.portCheckPoll = wait, poll })
}

// Another user of this computer holds the server's address: pb shows the one this user's traffic really goes to.
func TestServiceAddressesAreTheOnesThisComputerServes(t *testing.T) {
	host := lanroute.HostID("svc_lan", "127.100.128.7")
	moved := map[string]string{"svc_nas": "127.100.200.1", host: "127.100.200.2"}
	services := servicesHere([]api.Service{{ID: "svc_nas", Address: "127.100.128.5"}, {ID: "svc_cam", Address: "127.100.128.6"}}, moved, sshnames.Endings{})
	hosts := subnetHostsHere("svc_lan", []api.SubnetHost{{IP: "192.168.1.50", Address: "127.100.128.7"}, {IP: "192.168.1.51", Address: "127.100.128.8"}}, moved)
	got := []string{services[0].Address, services[1].Address, hosts[0].Address, hosts[1].Address}
	if want := []string{"127.100.200.1", "127.100.128.6", "127.100.200.2", "127.100.128.8"}; !slices.Equal(got, want) {
		t.Errorf("addresses = %v, want %v", got, want)
	}
}

// A service of a machine is found by its name alone while only one has it; a full name always wins.
func TestResolveServiceByItsShortName(t *testing.T) {
	service := func(id, name, full string) string {
		return `{"id":"` + id + `","name":"` + name + `","names":["` + full + `"],"kind":"host","target":"192.168.1.20"}`
	}
	deps := tunnelCommandFixture(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"data":{"items":[`+strings.Join([]string{
			service("svc_1", "camera", "camera.homelab"), service("svc_2", "nas", "nas.homelab"), service("svc_3", "nas", "nas.attic"),
			service("svc_4", "web", "web.homelab"), service("svc_5", "web", "web")}, ",")+`],"pagination":{"limit":200,"offset":0,"total":5,"next_offset":null}}}`)
	})
	client, err := deps.client(nil)
	if err != nil {
		t.Fatal(err)
	}
	for ref, want := range map[string]string{"camera": "svc_1", "Camera.homelab": "svc_1", "nas.attic": "svc_3", "web": "svc_5", "svc_2": "svc_2"} {
		if got, err := resolveService(t.Context(), client, ref); err != nil || got.ID != want {
			t.Errorf("%s = %s, %v; want %s", ref, got.ID, err, want)
		}
	}
	if _, err := resolveService(t.Context(), client, "nas"); err == nil || !strings.Contains(userFacingError(err), "nas.homelab") || !strings.Contains(userFacingError(err), "nas.attic") {
		t.Errorf("two services of one name: %v", err)
	}
}
