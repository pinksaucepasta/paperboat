package rootupdate

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

// BusyPath is the host child's work-socket route (P3) that says whether an SSH stream or a file transfer is open.
const BusyPath = "/v1/local/busy"

const busyProbeTimeout = 5 * time.Second

// BusyFunc reports whether the host child is in the middle of work an update would interrupt.
type BusyFunc func(context.Context) (busy bool, reason string, err error)

type busyAnswer struct {
	Busy   bool   `json:"busy"`
	Reason string `json:"reason,omitempty"`
}

// HostBusy asks the host child over the work socket (statedir.WorkSocket / statedir.WorkPipe). owner is the login
// user's SID on Windows (the account allowed to serve the pipe) and ignored on Unix.
func HostBusy(owner string) BusyFunc {
	client := &http.Client{Timeout: busyProbeTimeout, Transport: &http.Transport{
		DialContext:       func(ctx context.Context, _, _ string) (net.Conn, error) { return dialWork(ctx, owner) },
		DisableKeepAlives: true,
	}}
	return func(ctx context.Context) (bool, string, error) {
		ctx, cancel := context.WithTimeout(ctx, busyProbeTimeout)
		defer cancel()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://paperboat"+BusyPath, nil)
		if err != nil {
			return false, "", err
		}
		response, err := client.Do(request)
		if err != nil {
			return false, "", err
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return false, "", fmt.Errorf("the host process answered %d to the busy check", response.StatusCode)
		}
		var answer busyAnswer
		if err := json.NewDecoder(io.LimitReader(response.Body, 4<<10)).Decode(&answer); err != nil {
			return false, "", err
		}
		if len(answer.Reason) > 64 {
			answer.Reason = answer.Reason[:64]
		}
		return answer.Busy, answer.Reason, nil
	}
}
