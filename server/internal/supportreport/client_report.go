package supportreport

import (
	"cmp"
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/getsentry/sentry-go"

	"github.com/pinksaucepasta/paperboat/shared/clientreport"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// maxClientReportsPerMinute bounds the clients' reports per server process, apart from the server's own failures, so
// that many failing clients never crowd those out.
const maxClientReportsPerMinute = 120

// CaptureClient records a failure pb or the app reported to this server under its reporter's account, and sends it to
// the owner's error tracker when there is one, as the server's own failures are. report must be Valid.
func (s *Service) CaptureClient(ctx context.Context, owner string, report clientreport.Report) {
	if s == nil || !report.Valid() || !tokenPattern.MatchString(owner) {
		return
	}
	now := time.Now().UTC()
	s.mu.Lock()
	admitted := s.clients.Take(now, maxClientReportsPerMinute, 1)
	s.mu.Unlock()
	if !admitted {
		s.dropped.Add(1)
		return
	}
	fault := faultFromReport(report)
	s.queueRecord(ctx, recordFromFault(fault, NewReference(), owner, "", report.Release, now), fault, nil, true)
}

// maxNodeReportsPerMinute bounds what all nodes together report per server process: 60 at most are other people's
// (controlplane.allPeoplesReportsBurst), so there is room for the owner's.
const maxNodeReportsPerMinute = 120

// CaptureNode sends a failure the relay or edge node reported to the tracker; without one it is dropped. The caller has
// set report.Component from the node's credential and bounded how much the node may send.
func (s *Service) CaptureNode(ctx context.Context, node string, report clientreport.NodeReport) {
	if s == nil || s.client == nil || !report.ValidNode() || !tokenPattern.MatchString(node) {
		return
	}
	now := time.Now().UTC()
	s.mu.Lock()
	admitted := s.nodes.Take(now, maxNodeReportsPerMinute, 1)
	s.mu.Unlock()
	if !admitted {
		s.dropped.Add(1)
		return
	}
	age := min(max(time.Duration(report.AgeSeconds), 0), clientreport.MaxAge/time.Second) * time.Second
	fault := faultFromReport(report.Report)
	s.queueItem(ctx, item{record: recordFromFault(fault, NewReference(), "", "", report.Release, now.Add(-age)), fault: fault, unexpected: true, node: node})
}

// reportProject is the project of the error tracker that component's reports belong to; "" is the server's own.
func reportProject(component string) string {
	switch component {
	case clientreport.CLI, clientreport.Daemon:
		return "pb"
	case clientreport.App:
		return "app"
	case clientreport.Relay:
		return "relay"
	case clientreport.Edge:
		return "edge"
	}
	return ""
}

func (s *Service) trackerFor(component string) *sentry.Client {
	if client := s.projects[reportProject(component)]; client != nil {
		return client
	}
	return s.client
}

func faultFromReport(report clientreport.Report) Fault {
	return Fault{
		SupportReference: report.SupportReference, Component: report.Component, Operation: report.Operation, Stage: report.Stage,
		Code: report.Code, Cause: report.Cause, ErrorType: report.ErrorType, ErrorChain: report.ErrorChain, Errno: report.Errno, HTTPStatus: report.HTTPStatus,
		SourceFile: report.SourceFile, SourceFunction: report.SourceFunction, SourceLine: report.SourceLine, Outcome: "failed", Severity: "error",
	}
}

// clientEvent is a client's or a node's failure as an event for the owner's tracker, from its tags; nil when they are not a valid report.
func clientEvent(e *sentry.Event) *sentry.Event {
	tags := e.Tags
	r := clientreport.Report{
		SupportReference: tags["support_reference"], Component: tags["component"], Release: cmp.Or(e.Release, "unknown"), // named only on the way out (process)
		Operation: tags["operation"], Stage: tags["stage"],
		Code: tags["code"], Cause: tags["cause"], ErrorType: tags["error_type"], SourceFile: tags["source_file"], SourceFunction: tags["source_function"],
	}
	chain, _ := e.Contexts["fault"]["error_chain"].([]string)
	if tags["error_chain"] != "" {
		chain = strings.Split(tags["error_chain"], ",")
	}
	r.ErrorChain = chain
	for key, value := range map[string]*int{"source_line": &r.SourceLine, "errno": &r.Errno, "http_status": &r.HTTPStatus} {
		if tags[key] != "" {
			number, err := strconv.Atoi(tags[key])
			if err != nil {
				return nil
			}
			*value = number
		}
	}
	if !r.Valid() && !r.ValidNode() {
		return nil
	}
	clean := map[string]string{}
	for _, key := range []string{"support_reference", "component", "operation", "stage", "code", "cause", "error_type", "source_file", "source_function", "source_line", "errno", "http_status"} {
		if tags[key] != "" && tags[key] != "0" {
			clean[key] = tags[key]
		}
	}
	if node := tags["node"]; tokenPattern.MatchString(node) {
		clean["node"] = node
	}
	if len(chain) > 0 {
		clean["error_chain"] = strings.Join(chain, ",")
	}
	out := &sentry.Event{EventID: e.EventID, Timestamp: e.Timestamp, Level: sentry.LevelError, Platform: "go", Sdk: reporting.SDK(), Release: e.Release, Environment: e.Environment, Tags: clean,
		Fingerprint: []string{"{{ default }}", r.Component, r.Stage, r.Code, r.Cause, r.ErrorType, r.SourceFile, r.SourceFunction},
		Exception:   []sentry.Exception{{Type: r.Code, Value: r.Cause}}}
	if r.Code == logCode { // a logged failure is named by where it was logged, as the server's own are
		reporting.FinishLogEvent(out, e)
	}
	return out
}
