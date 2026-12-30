package controlplane

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/shared/clientreport"
)

// How many error reports the server takes from nodes. A node sends each kind of failure a few times and then once an hour.
// A person's or a team's nodes share one more limit, so that however many they add, others still get through.
const (
	nodeReportsBurst      = 30
	nodeReportsPerHour    = 4 // about 100 a day
	peoplesReportsBurst   = 60
	peoplesReportsPerHour = 10 // about 250 a day
	reportLimitKeys       = 10000
)

type reportingNodeKey struct{}

type nodeReports struct {
	service        *supportreport.Service
	nodes, peoples *ratelimit.Limiter
}

// SetNodeReports is where the relays' and edges' own error reports go.
func (s *EdgeService) SetNodeReports(service *supportreport.Service) {
	s.nodeReports = &nodeReports{service: service,
		nodes:   ratelimit.NewPerHour(nodeReportsPerHour, nodeReportsBurst, reportLimitKeys),
		peoples: ratelimit.NewPerHour(peoplesReportsPerHour, peoplesReportsBurst, reportLimitKeys)}
}

// handleNodeReport takes one error report of a relay or an edge. Which node it is and which of the two programs comes from
// the credential, never from the report, and a report outside the programs' fixed words is refused.
func (s *EdgeService) handleNodeReport(w http.ResponseWriter, r *http.Request) {
	node, _ := r.Context().Value(reportingNodeKey{}).(string)
	if node == "" || s.nodeReports == nil {
		writeEdgeError(w, r, http.StatusUnauthorized, "unauthenticated", false, 0)
		return
	}
	limited := func(l *ratelimit.Limiter, key string) bool {
		ok, wait := l.Allow(key)
		if !ok {
			w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
			writeEdgeError(w, r, http.StatusTooManyRequests, "rate_limited", true, int(wait/time.Millisecond))
		}
		return !ok
	}
	if limited(s.nodeReports.nodes, node) {
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, clientreport.MaxBytes+1))
	var report clientreport.NodeReport
	if err != nil || len(body) > clientreport.MaxBytes || json.Unmarshal(body, &report) != nil {
		writeEdgeError(w, r, http.StatusBadRequest, "invalid_request", false, 0)
		return
	}
	var capability, scope, scopeID string
	err = s.store.SQL().QueryRowContext(r.Context(), `SELECT capability,scope_kind,scope_id FROM paperboat.selfhost_installations WHERE node_id=$1 AND state='active'`, node).Scan(&capability, &scope, &scopeID)
	if errors.Is(err, sql.ErrNoRows) {
		writeEdgeError(w, r, http.StatusUnauthorized, "unauthenticated", false, 0)
		return
	}
	if err != nil {
		writeEdgeError(w, r, http.StatusServiceUnavailable, "control_unavailable", true, 1000, err)
		return
	}
	if scope != "global" && limited(s.nodeReports.peoples, scope+"/"+scopeID) {
		return
	}
	report.Component = clientreport.Relay
	if capability == "tunnel" {
		report.Component = clientreport.Edge
	}
	if !report.ValidNode() {
		writeEdgeError(w, r, http.StatusBadRequest, "invalid_request", false, 0)
		return
	}
	s.nodeReports.service.CaptureNode(r.Context(), node, report)
	w.WriteHeader(http.StatusNoContent)
}
