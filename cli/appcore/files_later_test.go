//go:build linux

package appcore

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
)

// startingHost is online, but its Paperboat has not reported that it takes files yet.
const startingHost = `{"id":"mch_new","alias":"pi","platform":"linux","state":"online","online":true,"capabilities":{"file_receive":{"configured":true,"observed":false}}}`

// laterWorld is an account with laptop (offline), pi (starting) and the machines it lists, whose nas (mch_1) sends files on.
type laterWorld struct {
	mu       sync.Mutex
	machines string
	holders  map[string]string // what the server says about who keeps files, by the computer they are for
	fail     string            // the computer nas cannot send to, once
	uploads  int
	asked    []string // "computer holder remove" of each send nas was asked for
	sources  []string // the sending machine of each question who keeps files
}

func (l *laterWorld) serve(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case r.URL.Path == "/v1/machines":
		fmt.Fprintf(w, `{"data":{"items":[%s],"pagination":{"limit":200,"offset":0,"total":%d,"next_offset":null}}}`, l.machines, strings.Count(l.machines, `"alias"`))
	case r.URL.Path == "/v1/machines/mch_1":
		fmt.Fprint(w, `{"data":`+ownHost+`}`)
	case r.URL.Path == "/v1/machines/mch_off":
		fmt.Fprint(w, `{"data":`+offlineHost+`}`)
	case r.URL.Path == "/v1/machines/mch_new":
		fmt.Fprint(w, `{"data":`+startingHost+`}`)
	case r.URL.Path == "/v1/team-inbox/holders":
		l.sources = append(l.sources, r.URL.Query().Get("source_machine_id"))
		fmt.Fprint(w, `{"data":`+l.holders[r.URL.Query().Get("destination_machine_id")]+`}`)
	case r.URL.Path == "/v1/team-inbox/send-mode":
		fmt.Fprint(w, `{"data":{"own":true}}`)
	case r.URL.Path == "/v1/sends/prepare":
		fmt.Fprint(w, `{"data":`+boundPrepared+`}`)
	default:
		fmt.Fprint(w, `{"data":{}}`)
	}
}

// nas is the Inbox of the machine that sends on. It has an older photo.jpg, so the uploaded one got another name.
func (l *laterWorld) nas(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		inboxList(w, 2, `{"id":"0123456789abcdef","name":"photo.jpg","size":9,"received_at":"2026-12-01T09:00:00Z"}`,
			`{"id":"fedcba9876543210","name":"photo (1).jpg","size":5,"received_at":"2026-12-01T10:00:00Z"}`)
		return
	}
	var ask struct {
		MachineID string `json:"machine_id"`
		HolderID  string `json:"holder_id"`
		Remove    bool   `json:"remove"`
		Poll      bool   `json:"poll"`
	}
	_ = json.NewDecoder(r.Body).Decode(&ask)
	l.mu.Lock()
	defer l.mu.Unlock()
	if !strings.HasSuffix(r.URL.Path, "/fedcba9876543210") {
		l.asked = append(l.asked, "the wrong file "+r.URL.Path)
	}
	switch {
	case !ask.Poll:
		l.asked = append(l.asked, fmt.Sprintf("%s %s %v", ask.MachineID, ask.HolderID, ask.Remove))
		_, _ = io.WriteString(w, `{"state":"sending","sent":1,"size":5}`)
	case ask.MachineID == l.fail:
		l.fail = ""
		_, _ = io.WriteString(w, `{"state":"failed","size":5,"error":"destination_busy"}`)
	default:
		_, _ = io.WriteString(w, `{"state":"sent","sent":5,"size":5}`)
	}
}

func (l *laterWorld) start(t *testing.T) (*Core, *eventPlatform) {
	t.Helper()
	c, p, m := machineCore(t, l.nas)
	m.server.Store(http.HandlerFunc(l.serve))
	override(t, &laterPoll, 10*time.Millisecond)
	override(t, &prepareSendLease, func(context.Context, *session, resolver.ConnectInfo, string) (tunnel.DirectTransferStreamOpener, error) {
		return silentLease{}, nil
	})
	override(t, &sendBatch, func(context.Context, *filetransfer.NativeClient, string, string, []filetransfer.Source) ([]string, error) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.uploads++
		return []string{"/home/me/Downloads/Paperboat/photo (1).jpg"}, nil
	})
	return c, &p.eventPlatform
}

func (l *laterWorld) send(t *testing.T, c *Core) []string {
	t.Helper()
	out, err := c.SendFilesLater(`["mch_off","mch_new"]`, fmt.Sprintf(`[{"fd":%d,"name":"photo.jpg","size":5}]`, detachedFD(t, "photo.jpg", "hello")))
	if err != nil {
		t.Fatal(err)
	}
	var started struct{ TransferIDs []string }
	if err := json.Unmarshal([]byte(out), &started); err != nil || len(started.TransferIDs) != 2 {
		t.Fatalf("started %s, %v", out, err)
	}
	return started.TransferIDs
}

// ended returns how each transfer in ids ended, "state message".
func ended(t *testing.T, p *eventPlatform, ids ...string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for deadline := time.After(10 * time.Second); len(out) < len(ids); {
		select {
		case event := <-p.events:
			id, _ := event["transferId"].(string)
			if state, _ := event["state"].(string); event["type"] == "transfer" && slices.Contains(ids, id) && (state == "done" || state == "failed") {
				out[id] = fmt.Sprint(state, " ", event["message"])
			}
		case <-deadline:
			t.Fatalf("only %v ended", out)
		}
	}
	return out
}

const (
	nasKeeps        = `{"holders":[{"machine_id":"mch_team","name":"team-host","kind":"team"},{"machine_id":"mch_1","name":"nas","kind":"own"}],"stored":false,"not_allowed":false}`
	storageKeeps    = `{"holders":[],"stored":true,"not_allowed":false}`
	nobodyKeepsThem = `{"holders":[],"stored":false,"not_allowed":false}`
	policyRefuses   = `{"holders":[],"stored":false,"not_allowed":true}`
)

// The files travel to an online machine of the account once; it sends them on, to storage or a machine that keeps them, and
// drops its copy with the last send. A send that failed is retried without uploading again.
func TestSendLaterUploadsOnceAndRetries(t *testing.T) {
	l := &laterWorld{machines: teamHost + "," + offlineHost + "," + ownHost, fail: "mch_new", holders: map[string]string{"mch_off": nasKeeps, "mch_new": storageKeeps}}
	c, p := l.start(t)
	ids := l.send(t, c)
	got := ended(t, p, ids...)
	if want := "done nas has 1 file for laptop and sends it when laptop is back. nas must be on at that time."; got[ids[0]] != want {
		t.Errorf("laptop: %q, want %q", got[ids[0]], want)
	}
	if !strings.HasPrefix(got[ids[1]], "failed pi is receiving too many files.") {
		t.Errorf("pi: %q", got[ids[1]])
	}
	idle(t, c, ids[1])
	call(t, c, "files.retry", `{"transferId":"`+ids[1]+`"}`)
	if again := ended(t, p, ids[1])[ids[1]]; again != "done 1 file in storage for pi. It arrives when pi is ready." {
		t.Errorf("pi again: %q", again)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.uploads != 1 {
		t.Errorf("%d uploads, want 1", l.uploads)
	}
	slices.Sort(l.asked[:2]) // the two may take their turns in any order
	if len(l.asked) != 3 || !strings.HasPrefix(l.asked[0], "mch_new  ") || !strings.HasPrefix(l.asked[1], "mch_off mch_1 ") || l.asked[2] != "mch_new  true" {
		t.Errorf("nas was asked %q", l.asked)
	}
}

func TestSendLaterSaysWhyNothingKeepsTheFiles(t *testing.T) {
	for name, tc := range map[string]struct{ machines, holders, laptop, pi string }{
		"no machine is on": {offlineHost + "," + startingHost, nobodyKeepsThem, "laptop is offline, and no machine that is on can keep the files.", "Paperboat is starting on pi, and no machine that is on can keep the files."},
		"nobody may keep":  {ownHost, nobodyKeepsThem, "Turn on a machine signed in to pb, or send when laptop is back.", "Turn on a machine signed in to pb, or send when pi is ready."},
		"the policy":       {ownHost, policyRefuses, "laptop is offline, and the team’s policy (hold_files)", "Paperboat is starting on pi, and the team’s policy (hold_files)"},
	} {
		t.Run(name, func(t *testing.T) {
			l := &laterWorld{machines: tc.machines, holders: map[string]string{"mch_off": tc.holders, "mch_new": tc.holders}}
			c, p := l.start(t)
			ids := l.send(t, c)
			got := ended(t, p, ids...)
			if !strings.HasPrefix(got[ids[0]], "failed ") || !strings.Contains(got[ids[0]], tc.laptop) || !strings.Contains(got[ids[1]], tc.pi) || l.uploads != 0 {
				t.Errorf("%q after %d uploads", got, l.uploads)
			}
		})
	}
}

func TestFilesKeepers(t *testing.T) {
	l := &laterWorld{machines: offlineHost + "," + startingHost + "," + ownHost, holders: map[string]string{"mch_off": nasKeeps, "mch_new": policyRefuses}}
	c, _ := l.start(t)
	keepers := call(t, c, "files.keepers", `{"machineIds":["mch_off","mch_new"]}`)["keepers"].([]any)
	first, second := keepers[0].(map[string]any), keepers[1].(map[string]any)
	if first["id"] != "mch_off" || first["holder"] != "nas" || first["holderId"] != "mch_1" || first["stored"] != false || second["holder"] != "" || second["holderId"] != nil || second["notAllowed"] != true {
		t.Fatalf("keepers = %v", keepers)
	}
	l.mu.Lock()
	l.machines, l.sources = offlineHost, nil
	l.mu.Unlock()
	// Files a machine already has are sent by that machine, whatever else is on.
	far := call(t, c, "files.keepers", `{"machineIds":["mch_off"],"carrierId":"mch_far"}`)["keepers"].([]any)[0].(map[string]any)
	l.mu.Lock()
	sources := l.sources
	l.mu.Unlock()
	if far["holderId"] != "mch_team" || !slices.Equal(sources, []string{"mch_far"}) {
		t.Fatalf("keepers of mch_far = %v, asked for %q", far, sources)
	}
	if keepers = call(t, c, "files.keepers", `{"machineIds":["mch_off"]}`)["keepers"].([]any); keepers[0].(map[string]any)["holder"] != nil {
		t.Fatalf("with no machine on: %v", keepers)
	}
}
