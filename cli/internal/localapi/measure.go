package localapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"

	"github.com/pinksaucepasta/paperboat/cli/internal/netlatency"
)

const maxMeasureBytes = 64 << 10

type measureRequest struct {
	Nodes []netlatency.Target `json:"nodes"`
}

type measureAnswer struct {
	Times []netlatency.Measurement `json:"times"`
}

func (m measureRequest) valid() bool {
	for _, node := range m.Nodes {
		if _, port, err := net.SplitHostPort(node.Address); err != nil || port == "" || node.NodeID == "" || len(node.NodeID) > 128 {
			return false
		}
	}
	return len(m.Nodes) != 0 && len(m.Nodes) <= netlatency.MaxTargets
}

// measure answers the worker's POST /v1/measure: this daemon measures every node of this machine, so that one that is a relay and a
// tunnel edge at once is measured once.
func (s *Server) measure(w http.ResponseWriter, r *http.Request, requestID string) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, requestID, "method_not_allowed", "use POST to measure nodes")
		return
	}
	var request measureRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxMeasureBytes))
	decoder.DisallowUnknownFields()
	var extra any
	if decoder.Decode(&request) != nil || decoder.Decode(&extra) != io.EOF || !request.valid() {
		writeError(w, http.StatusBadRequest, requestID, "invalid_request", "invalid nodes to measure")
		return
	}
	if s.config.Measure == nil {
		writeError(w, http.StatusServiceUnavailable, requestID, "unavailable", "this daemon does not measure nodes")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(measureAnswer{Times: s.config.Measure(r.Context(), request.Nodes)})
}

// Measure asks the daemon for this machine's connect time to nodes. The answer also has the relays it measured on its own; a node that
// did not answer is absent.
func (c *Client) Measure(ctx context.Context, nodes []netlatency.Target) ([]netlatency.Measurement, error) {
	request := measureRequest{Nodes: nodes}
	if !request.valid() {
		return nil, ErrInvalidConfig
	}
	defer c.http.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	body, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://paperboat.local/v1/measure", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var answer measureAnswer
	if resp.StatusCode != http.StatusOK {
		return nil, ErrTransportUnavailable
	}
	if decodeStrictJSON(io.LimitReader(resp.Body, maxMeasureBytes), &answer) != nil {
		return nil, ErrInvalidResponse
	}
	return answer.Times, nil
}
