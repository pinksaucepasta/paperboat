//go:build linux

package appcore

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// A push looks for files at once instead of at the next poll, and is answered only when they are on their way: Android
// stops the app when nothing is in progress after that. The first answer fails, as on a phone that has no network yet.
func TestAPushCollectsWhatWaitsBeforeItIsAnswered(t *testing.T) {
	c, _ := sendCore(t)
	lists := 0
	list := func(context.Context) ([]api.AppDelivery, error) {
		switch lists++; lists {
		case 1:
			return nil, nil
		case 2:
			return nil, context.DeadlineExceeded
		}
		return []api.AppDelivery{{ID: "d1", FileCount: 1, TotalBytes: 5}}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	collect := func(ctx context.Context, _ api.AppDelivery, _ *deliveryProgress) bool {
		<-ctx.Done()
		return false
	}
	r := &receiver{done: make(chan struct{}), look: make(chan chan struct{})}
	go func() {
		defer close(r.done)
		c.receiveLoop(ctx, r, list, collect)
	}()
	waited, stop := context.WithTimeout(ctx, deliveryPoll/2)
	defer stop()
	r.lookNow(waited)
	if waited.Err() != nil || !r.busy() {
		t.Fatalf("answered with busy=%v, %v", r.busy(), waited.Err())
	}
	cancel()
	<-r.done
	r.lookNow(context.Background()) // a loop that ended keeps nobody waiting
}

func TestThePhoneReportsItsPushAddress(t *testing.T) {
	reported := make(chan api.AppDevice, 4)
	c, _, m := machineCore(t, func(http.ResponseWriter, *http.Request) {})
	m.server.Store(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut:
			var device api.AppDevice
			if err := json.NewDecoder(r.Body).Decode(&device); err != nil {
				t.Error(err)
			}
			reported <- device
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/v1/client-configuration":
			fmt.Fprint(w, `{"data":{"version":"1","machines_url":"https://console.example.test/machines","push_public_key":"BKey"}}`)
		default:
			fmt.Fprint(w, `{"data":{}}`)
		}
	}))
	if key, err := c.pushKey(nil); err != nil || key.(map[string]any)["key"] != "BKey" {
		t.Fatalf("key %v, %v", key, err)
	}
	c.SetDevice("Google Pixel 6a", "16", "1.4.0")
	if _, err := c.pushAddress(arguments{"address": "https://fcm.googleapis.com/fcm/send/old", "key": "another server's"}); err != nil || len(reported) != 0 {
		t.Fatalf("an address for another server was reported: %v", err)
	}
	if _, err := c.pushAddress(arguments{"address": "https://fcm.googleapis.com/fcm/send/x", "key": "BKey"}); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-reported:
		if got.PushAddress != "https://fcm.googleapis.com/fcm/send/x" || got.Model != "Google Pixel 6a" {
			t.Fatalf("reported %+v", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("not reported")
	}
}

// A server with no address for this phone has the app register again, and not at every list while that fails.
func TestTheAppIsAskedToRegisterAgainWhenTheServerHasNoAddress(t *testing.T) {
	c, p := apiCore(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"deliveries":[],"push_address_missing":true}}`)
	})
	for range 3 {
		if _, err := c.listDeliveries(context.Background(), c.session); err != nil {
			t.Fatal(err)
		}
	}
	if event := nextEvent(t, p); event["type"] != "push.missing" {
		t.Fatalf("event = %v; want push.missing", event)
	}
	// Then what is told at the first list alone: that no terminal needs the person.
	if event := nextEvent(t, p); event["type"] != "terminal.attention" || len(p.events) != 0 {
		t.Fatalf("events = %v and %d more; want push.missing once", event, len(p.events))
	}
}
