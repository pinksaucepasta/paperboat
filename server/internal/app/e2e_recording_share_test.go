package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// shareRecording records a command on another machine and shares it with the real pb: the link is made and shown again,
// it opens for somebody who is not signed in, with the ticket that reads the recording, and stopping it ends that at once.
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
	// open is the link's page asking for the recording, signed out: the status and what it got.
	open := func() (int, map[string]any, error) {
		share, _, _ := strings.Cut(link[strings.LastIndex(link, "/")+1:], "#")
		body, _ := json.Marshal(map[string]string{"browser_public_key_sha256": strings.Repeat("a1", 32)})
		request, err := http.NewRequest(http.MethodPost, e.serverURL()+"/v1/recording-shares/"+share+"/open", bytes.NewReader(body))
		if err != nil {
			return 0, nil, err
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Origin", e.serverURL())
		response, err := e.serverClient.Do(request)
		if err != nil {
			return 0, nil, err
		}
		defer response.Body.Close()
		var out struct{ Data map[string]any }
		return response.StatusCode, out.Data, json.NewDecoder(response.Body).Decode(&out)
	}
	e.step("recording: share it with anyone", func() error {
		out, err := e.pb(from, "recordings", "share", id, "--public")
		if err != nil {
			return err
		}
		link, _, _ = strings.Cut(out, "\n")
		if again, err := e.pb(from, "recordings", "share", id); err != nil || !strings.HasPrefix(again, link+"\n") {
			return fmt.Errorf("the link again is another one: %w", err)
		}
		return nil
	})
	e.step("recording: the link opens signed out", func() error {
		status, got, err := open()
		if err != nil || status != http.StatusOK || got["recording_id"] != id || got["key_sealed"] == nil || got["name_sealed"] == nil || got["ticket"] == nil {
			return fmt.Errorf("status %d, %d fields, %w", status, len(got), err)
		}
		return nil
	})
	e.step("recording: stop sharing", func() error {
		if _, err := e.pb(from, "recordings", "share", "stop", id); err != nil {
			return err
		}
		if status, _, err := open(); status != http.StatusNotFound {
			return fmt.Errorf("the stopped link answers %d, %v", status, err)
		}
		return nil
	})
}
