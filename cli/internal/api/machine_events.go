package api

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"io"
	"net/http"
	"net/url"
)

const machineEventsResponseLimit = 4 << 10

// WaitMachineEvents holds one request open for up to the server's hold time on a machine of the
// signed-in account. known maps each topic to the generation last seen; the answer holds only the
// topics whose generation is higher, or nothing after the hold time. Generations carry no data.
func (c *Client) WaitMachineEvents(ctx context.Context, machineID string, known map[string]int64) (map[string]int64, error) {
	if machineID == "" {
		return nil, fmt.Errorf("machine events need a machine id")
	}
	return c.waitEvents(ctx, "/v1/machines/"+url.PathEscape(machineID)+"/events/wait", known)
}

// WaitAccountEvents is WaitMachineEvents for the signed-in account's own topics (POST /v1/account/events/wait: the
// phone app holds one). The server answers only for the topics named in known, so a topic is waited on by being
// listed, with generation 0 when none is known yet.
func (c *Client) WaitAccountEvents(ctx context.Context, known map[string]int64) (map[string]int64, error) {
	return c.waitEvents(ctx, "/v1/account/events/wait", known)
}

func (c *Client) waitEvents(ctx context.Context, endpoint string, known map[string]int64) (map[string]int64, error) {
	if known == nil {
		known = map[string]int64{}
	}
	request, _, supportReference, path, err := c.newRequest(httptransport.LongPoll(ctx), http.MethodPost, endpoint, struct {
		Topics map[string]int64 `json:"topics"`
	}{known}, nil)
	if err != nil {
		return nil, err
	}
	// A wait is a read: net/http resends it on a fresh connection when a server rollout closed the
	// kept-alive one it was written onto. A nil value is not sent on the wire.
	request.Header["Idempotency-Key"] = nil
	response, err := c.http.Do(request)
	if err != nil {
		return nil, fmt.Errorf("call POST %s: %w", path, err)
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusNoContent:
		return nil, nil
	case http.StatusOK:
		var answer struct {
			Topics map[string]int64 `json:"topics"`
		}
		if err := json.NewDecoder(io.LimitReader(response.Body, machineEventsResponseLimit)).Decode(&answer); err != nil {
			return nil, &ResponseDecodeError{Err: err}
		}
		return answer.Topics, nil
	default:
		var envelope apiEnvelope
		decodeErr := json.NewDecoder(io.LimitReader(response.Body, machineEventsResponseLimit)).Decode(&envelope)
		return nil, c.responseError(response, path, supportReference, envelope, decodeErr)
	}
}
