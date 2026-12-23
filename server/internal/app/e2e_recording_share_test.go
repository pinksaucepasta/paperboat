package app

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
)

// shareRecording records a command on another machine and shares it with the real pb: the link is made and shown again,
// it asks whoever is signed out to sign in, gives the person on its list the ticket that reads the recording, and stopping
// it ends that at once.
func (e *e2eCore) shareRecording(from, on string) {
	var id, link string
	e.step("recording: a recorded command", func() error {
		return waitFor(90*time.Second, func() error {
			return e.pbWant("rec-42", from, "exec", on, "--record", "--", "sh", "-c", "echo rec-$((6*7))")
		})
	})
	e.step("recording: it is listed as ended", func() error {
		return waitFor(60*time.Second, func() error {
			var list struct {
				Data struct {
					Recordings []struct{ ID, State string }
				}
			}
			if err := e.pbJSON(&list, from, "recordings", "list"); err != nil {
				return err
			}
			for _, r := range list.Data.Recordings {
				if r.State == "ended" {
					id = r.ID
					return nil
				}
			}
			return fmt.Errorf("listed %+v", list.Data.Recordings)
		})
	})
	// open is the link's page asking for the recording: the status and what it got.
	open := func(signedIn bool) (int, map[string]any, error) {
		share, _, _ := strings.Cut(link[strings.LastIndex(link, "/")+1:], "#")
		body, _ := json.Marshal(map[string]string{"browser_public_key_sha256": base64.RawURLEncoding.EncodeToString(make([]byte, 32))})
		request, err := http.NewRequest(http.MethodPost, e.serverURL()+"/v1/recording-shares/"+share+"/open", bytes.NewReader(body))
		if err != nil {
			return 0, nil, err
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Origin", e.serverURL())
		if signedIn {
			request.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: e2eSession})
		}
		response, err := e.serverClient.Do(request)
		if err != nil {
			return 0, nil, err
		}
		defer response.Body.Close()
		var out struct{ Data map[string]any }
		return response.StatusCode, out.Data, json.NewDecoder(response.Body).Decode(&out)
	}
	e.step("recording: share it by link", func() error {
		out, err := e.pb(from, "recordings", "share", id, "--allow", "e2e@example.test")
		if err != nil {
			return err
		}
		link, _, _ = strings.Cut(out, "\n")
		if again, err := e.pb(from, "recordings", "share", id); err != nil || !strings.HasPrefix(again, link+"\n") {
			return fmt.Errorf("the link again is another one: %w", err)
		}
		return nil
	})
	e.step("recording: the link asks a stranger to sign in", func() error {
		if status, got, err := open(false); status != http.StatusUnauthorized || got != nil {
			return fmt.Errorf("status %d, %d fields, %v", status, len(got), err)
		}
		return nil
	})
	e.step("recording: the link opens for the person on its list", func() error {
		status, got, err := open(true)
		if err != nil || status != http.StatusOK || got["recording_id"] != id || got["key_sealed"] == nil || got["name_sealed"] == nil || got["ticket"] == nil {
			return fmt.Errorf("status %d, %d fields, %v", status, len(got), err)
		}
		return nil
	})
	e.step("recording: stop sharing", func() error {
		if _, err := e.pb(from, "recordings", "share", "stop", id); err != nil {
			return err
		}
		if status, _, err := open(true); status != http.StatusNotFound {
			return fmt.Errorf("the stopped link answers %d, %v", status, err)
		}
		return nil
	})
}
