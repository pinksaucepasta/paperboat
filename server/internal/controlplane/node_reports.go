package controlplane

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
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
	peoplesReportsBurst   = 30
	peoplesReportsPerHour = 10 // about 250 a day
	// Of all people's nodes together: under half of the 5,000 a day that the tracker takes of relays or edges, so the owner's nodes are heard.
	allPeoplesReportsBurst   = 60
	allPeoplesReportsPerHour = 80
	reportLimitKeys          = 10000
	// A node sends its log lines six times a minute at most.
	nodeLinesPerHour, peoplesLinesPerHour = 400, 1200
)

type reportingNodeKey struct{}

type nodeReports struct {
	service                 *supportreport.Service
	nodes, peoples          *ratelimit.Limiter
	nodeLines, peoplesLines *ratelimit.Limiter
	allPeoples              *ratelimit.Limiter
}

// SetNodeReports is where the relays' and edges' own error reports go.
func (s *EdgeService) SetNodeReports(service *supportreport.Service) {
	s.nodeReports = &nodeReports{service: service,
		nodes:        ratelimit.NewPerHour(nodeReportsPerHour, nodeReportsBurst, reportLimitKeys),
		peoples:      ratelimit.NewPerHour(peoplesReportsPerHour, peoplesReportsBurst, reportLimitKeys),
		nodeLines:    ratelimit.NewPerHour(nodeLinesPerHour, nodeReportsBurst, reportLimitKeys),
		peoplesLines: ratelimit.NewPerHour(peoplesLinesPerHour, peoplesReportsBurst, reportLimitKeys),
		allPeoples:   ratelimit.NewPerHour(allPeoplesReportsPerHour, allPeoplesReportsBurst, 1)}
}

// reportingNode is the node whose credential the request carries, and which of the two programs it runs; peoples is
// whether it is not the server owner's. It answers the request and is
// false when there is none or it, or its owner's nodes together, sent too much.
func (s *EdgeService) reportingNode(w http.ResponseWriter, r *http.Request, perNode, perOwner *ratelimit.Limiter) (node, component string, peoples, ok bool) {
	node, _ = r.Context().Value(reportingNodeKey{}).(string)
	if node == "" {
		writeEdgeError(w, r, http.StatusUnauthorized, "unauthenticated", false, 0)
		return "", "", false, false
	}
	limited := func(l *ratelimit.Limiter, key string) bool {
		ok, wait := l.Allow(key)
		if !ok {
			writeEdgeError(w, r, http.StatusTooManyRequests, "rate_limited", true, int(wait/time.Millisecond))
		}
		return !ok
	}
	if limited(perNode, node) {
		return "", "", false, false
	}
	var capability, scope, scopeID string
	err := s.store.SQL().QueryRowContext(r.Context(), `SELECT capability,scope_kind,scope_id FROM paperboat.selfhost_installations WHERE node_id=$1 AND state='active'`, node).Scan(&capability, &scope, &scopeID)
	if errors.Is(err, sql.ErrNoRows) {
		writeEdgeError(w, r, http.StatusUnauthorized, "unauthenticated", false, 0)
		return "", "", false, false
	}
	if err != nil {
		writeEdgeError(w, r, http.StatusServiceUnavailable, "control_unavailable", true, 1000, err)
		return "", "", false, false
	}
	peoples = scope != "global"
	if peoples && limited(perOwner, scope+"/"+scopeID) {
		return "", "", false, false
	}
	if capability == "tunnel" {
		return node, clientreport.Edge, peoples, true
	}
	return node, clientreport.Relay, peoples, true
}

func readNodeBody(w http.ResponseWriter, r *http.Request, limit int64, into any) bool {
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil || int64(len(body)) > limit || json.Unmarshal(body, into) != nil {
		writeEdgeError(w, r, http.StatusBadRequest, "invalid_request", false, 0)
		return false
	}
	return true
}

// handleNodeReport takes one error report of a relay or an edge. Which node it is and which of the two programs comes from
// the credential, never from the report, and a report outside the programs' fixed words is refused.
func (s *EdgeService) handleNodeReport(w http.ResponseWriter, r *http.Request) {
	if s.nodeReports == nil {
		writeEdgeError(w, r, http.StatusUnauthorized, "unauthenticated", false, 0)
		return
	}
	node, component, peoples, ok := s.reportingNode(w, r, s.nodeReports.nodes, s.nodeReports.peoples)
	var report clientreport.NodeReport
	if !ok || !readNodeBody(w, r, clientreport.MaxBytes, &report) {
		return
	}
	report.Component = component
	if !report.ValidNode() {
		writeEdgeError(w, r, http.StatusBadRequest, "invalid_request", false, 0)
		return
	}
	if peoples {
		if ok, wait := s.nodeReports.allPeoples.Allow("all"); !ok {
			writeEdgeError(w, r, http.StatusTooManyRequests, "rate_limited", true, int(wait/time.Millisecond))
			return
		}
	}
	s.nodeReports.service.CaptureNode(r.Context(), node, report)
	w.WriteHeader(http.StatusNoContent)
}

// handleNodeLines takes log lines of a relay or an edge. Lines that hold anything else than a line may are left out.
func (s *EdgeService) handleNodeLines(w http.ResponseWriter, r *http.Request) {
	if s.nodeReports == nil {
		writeEdgeError(w, r, http.StatusUnauthorized, "unauthenticated", false, 0)
		return
	}
	node, component, peoples, ok := s.reportingNode(w, r, s.nodeReports.nodeLines, s.nodeReports.peoplesLines)
	var sent clientreport.NodeLines
	if !ok || !readNodeBody(w, r, clientreport.MaxNodeLinesBytes, &sent) {
		return
	}
	if len(sent.Lines) > clientreport.MaxNodeLines {
		writeEdgeError(w, r, http.StatusBadRequest, "invalid_request", false, 0)
		return
	}
	s.nodeReports.service.CaptureNodeLines(node, component, peoples, sent.Lines)
	w.WriteHeader(http.StatusNoContent)
}
