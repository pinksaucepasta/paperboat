// Package reporting emits deliberately minimal, privacy-safe service failures.
package reporting

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/getsentry/sentry-go/attribute"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"github.com/pinksaucepasta/paperboat/shared/lazyre"
	"github.com/pinksaucepasta/paperboat/shared/redact"
)

const (
	maxEvents = 8
	maxTraces = 128
	// maxLogs per minute: edge and relay log every failure and observation once they carry a DSN.
	maxLogs = 30
	// The pinned SDK metric queue holds 100 items. Reserve 64 cumulative
	// snapshots and eight drop/enable gauges; detailed signals get 28 items.
	maxDetailMetrics = 100 - maxSnapshots - 8
	maxSnapshots     = 64
	flushTimeout     = 2 * time.Second
)

// SnapshotInterval is how often edge and relay export cumulative metric snapshots (up to 72 items each): every 15 s
// was 280k items/day per process against a 5 GB/month free cap shared by every process; cumulative counters lose
// nothing at 5 minutes.
const SnapshotInterval = 5 * time.Minute

// DefaultTracesSampleRate is the share of Observe and ControlTrace calls whose transaction is sent. Each process starts at most
// maxTraces (128) a minute, so a process sends at most 128/60 x 0.005 = 0.011 tx/s however busy it is; six relay and edge processes
// stay under 0.07 tx/s, inside the 0.2 tx/s GlitchTip budget (server/docs/runbooks/support-references.md, "Trace sampling").
const DefaultTracesSampleRate = 0.005

// DefaultDSN and DefaultRelease are populated only in official release builds.
// Ordinary source builds leave both empty and therefore keep reporting disabled.
var (
	DefaultDSN     string
	DefaultRelease string
)

type Reporter struct {
	client                *sentry.Client
	hub                   *sentry.Hub
	enabled               bool
	logs, traces, metrics bool
	component             string
	region, instance      string
	node                  string
	localFault            func(Fault)
	flood                 *FloodGuard
	quotaMu               sync.Mutex
	sent                  atomic.Uint32
	logsSent              atomic.Uint32
	metricsSent           atomic.Uint32
	snapshotCursor        atomic.Uint64
	tracesSent            atomic.Uint32
	window                MinuteCounter // under quotaMu
	droppedLogs           atomic.Uint64
	droppedMetrics        atomic.Uint64
	droppedErrors         atomic.Uint64
	droppedTraces         atomic.Uint64
	fence                 Fence
	httpFailures          atomic.Uint64
	refusal               atomic.Pointer[string]
	streaks, httpStreaks  Streaks
	server                ServerTransport // set when the reports go to the node's server
}

// ServerTransport carries a relay's or an edge's error events to the server it is connected to (clientreport.NodeSender).
type ServerTransport interface {
	sentry.Transport
	UseServer(server, credential string, client *http.Client, path string)
}

// ServerQueueFile keeps the reports that wait for the server, in a node program's durable state directory.
const ServerQueueFile = "waiting-reports.json"

// NewNode is NewOrDisabled for a relay or an edge: its errors go to the tracker it was given, else through server to the
// server it is connected to, and then nothing but errors does.
func NewNode(component string, server ServerTransport) (*Reporter, error) {
	return orDisabled(component)(newOnNode(component, NodeName(), server))
}

// UseServer names the server of NewNode's transport, once the program knows it.
func (r *Reporter) UseServer(server, credential string, client *http.Client, path string) {
	if r != nil && r.server != nil {
		r.server.UseServer(server, credential, client, path)
	}
}

// NewOrDisabled is New for long-running services: a Sentry configuration that cannot be used must never stop a
// relay, edge or helper. It returns a reporter that reports nothing and the reason, for the caller to log as a warning.
func NewOrDisabled(component string) (*Reporter, error) {
	return NewOnNode(component, NodeName())
}

// NewOnNode is NewOrDisabled for a program that knows its node's name itself and does not read it from NodeNameEnv.
func NewOnNode(component, nodeName string) (*Reporter, error) {
	return orDisabled(component)(newOnNode(component, nodeName, nil))
}

func orDisabled(component string) func(*Reporter, error) (*Reporter, error) {
	return func(reporter *Reporter, err error) (*Reporter, error) {
		if err != nil {
			return &Reporter{component: component, localFault: writeLocalFault}, err
		}
		return reporter, nil
	}
}

func New(component string) (*Reporter, error) {
	return newOnNode(component, NodeName(), nil)
}

func newOnNode(component, nodeName string, server ServerTransport) (*Reporter, error) {
	if !components[component] {
		return nil, errors.New("unsupported Sentry component")
	}
	enabledText := strings.TrimSpace(os.Getenv("PAPERBOAT_SENTRY_ENABLED"))
	if enabledText != "" {
		enabled, err := strconv.ParseBool(enabledText)
		if err != nil {
			return nil, errors.New("PAPERBOAT_SENTRY_ENABLED must be a boolean")
		}
		if !enabled {
			return &Reporter{component: component, localFault: writeLocalFault}, nil
		}
	}
	envDSN, err := dsnFromEnvironment()
	if err != nil {
		return nil, err
	}
	if envDSN != "" {
		server = nil // the owner's own tracker
	}
	toServer := server != nil
	dsn := firstNonempty(envDSN, DefaultDSN)
	release := firstNonempty(os.Getenv("PAPERBOAT_SENTRY_RELEASE"), DefaultRelease)
	// The built-in address is Paperboat's own, and the machine may be anybody's: such a report says what failed and where
	// in the code, but nothing the owner wrote (their tags, an error's text), and an installation number instead of a name.
	builtIn := !toServer && envDSN == "" && strings.TrimSpace(DefaultDSN) != ""
	if builtIn {
		release = strings.TrimSpace(DefaultRelease)
	}
	if enabledText == "" && (toServer || strings.TrimSpace(DefaultDSN) == "") {
		return &Reporter{component: component, localFault: writeLocalFault}, nil
	}
	if dsn == "" && !toServer || release == "" {
		return nil, errors.New("enabled Sentry reporting requires PAPERBOAT_SENTRY_DSN and PAPERBOAT_SENTRY_RELEASE")
	}
	parsedDSN, err := url.Parse(dsn)
	if toServer {
		dsn = ""
	} else if err != nil || parsedDSN.Scheme != "https" || parsedDSN.Host == "" || parsedDSN.RawQuery != "" || parsedDSN.Fragment != "" {
		return nil, errors.New("PAPERBOAT_SENTRY_DSN must be an HTTPS DSN without query or fragment")
	}
	if !releasePattern.MatchString(release) {
		return nil, errors.New("PAPERBOAT_SENTRY_RELEASE must be a non-empty safe identifier")
	}
	logs, err := optionalBool("PAPERBOAT_SENTRY_LOGS_ENABLED", true)
	if err != nil {
		return nil, err
	}
	metrics, err := optionalBool("PAPERBOAT_SENTRY_METRICS_ENABLED", true)
	if err != nil {
		return nil, err
	}
	traceRate, err := optionalRate("PAPERBOAT_SENTRY_TRACES_SAMPLE_RATE", DefaultTracesSampleRate)
	if err != nil {
		return nil, err
	}
	environment := strings.TrimSpace(os.Getenv("PAPERBOAT_SENTRY_ENVIRONMENT"))
	if environment == "" {
		environment = "production"
	}
	if environment != safeToken(environment) {
		return nil, errors.New("PAPERBOAT_SENTRY_ENVIRONMENT must be a safe identifier")
	}
	region, instance, err := fleetEnvironment()
	if err != nil {
		return nil, err
	}
	node := nodeFromEnvironment()
	if !nodeNamePattern.MatchString(nodeName) {
		nodeName = ""
	}
	if builtIn {
		environment, region, instance, node = "self-hosted", "", "", ""
		if !installationPattern.MatchString(nodeName) {
			nodeName = ""
		}
	}
	transport := sentry.NewHTTPTransport()
	// Room for both allowances, so queued log events never crowd an explicit report out of the SDK's queue.
	transport.BufferSize = maxEvents + LogEventBurst
	transport.Timeout = flushTimeout
	config := options(component, release, dsn, transport)
	if toServer {
		config.Transport = server
		logs, metrics, traceRate = false, false, 0
	}
	config.BeforeSend = func(event *sentry.Event, _ *sentry.EventHint) *sentry.Event {
		clean := sanitizeEnvironment(event, component, release, environment, region, instance, node, nodeName)
		if clean != nil && builtIn {
			delete(clean.Tags, "error_message")
		}
		return clean
	}
	config.BeforeSendLog = func(log *sentry.Log) *sentry.Log {
		clean := sanitizeLog(log, component, release, environment, region, instance, node, nodeName)
		if clean != nil && builtIn {
			delete(clean.Attributes, "error_message")
		}
		return clean
	}
	config.BeforeSendMetric = func(metric *sentry.Metric) *sentry.Metric {
		return sanitizeMetric(metric, component, release, environment, region, instance, node, nodeName)
	}
	config.BeforeSendTransaction = func(event *sentry.Event, _ *sentry.EventHint) *sentry.Event {
		return sanitizeTransaction(event, component, release, environment, region, instance, node, nodeName)
	}
	config.EnableTracing = traceRate > 0
	config.TracesSampleRate = traceRate
	config.Environment = environment
	config.PropagateTraceparent = false
	config.TracePropagationTargets = []string{}
	r := &Reporter{enabled: true, logs: logs, traces: traceRate > 0, metrics: metrics, component: component, region: region, instance: instance, node: node, localFault: writeLocalFault, flood: NewFloodGuard(""), server: server}
	// Reports take the process's proxy choice (administrator, environment, then the OS proxy including PAC), so they
	// still arrive from a company network that allows only its proxy.
	config.HTTPTransport = sdkHTTPObserver{next: &http.Transport{Proxy: httptransport.ProxyFunc(httptransport.DefaultProxySource())}, failures: &r.httpFailures, refusal: &r.refusal}
	client, err := sentry.NewClient(config)
	if err != nil {
		return nil, errors.New("cannot configure Sentry reporting")
	}
	r.client, r.hub = client, sentry.NewHub(client, sentry.NewScope())
	return r, nil
}

// PersistFloodState keeps the repeated-error limits in path, so a crash-looping process that restarts does not get
// a fresh allowance each time. The directory must exist; an unwritable path only costs the persistence.
func (r *Reporter) PersistFloodState(path string) {
	if r != nil && r.flood != nil {
		r.flood.SetPath(path)
	}
}

// DiscardLocalFaults stops writing the local structured record of each failure to stderr, for a command whose
// stderr is a person's terminal and which prints its own message. SDK telemetry is unchanged. Call it before the
// reporter is used.
func (r *Reporter) DiscardLocalFaults() {
	if r != nil {
		r.localFault = func(Fault) {}
	}
}

// dsnFromEnvironment reads PAPERBOAT_SENTRY_DSN, or the file PAPERBOAT_SENTRY_DSN_FILE names: pbh hands the DSN to
// its containers as a file so it is not on a command line or in `docker inspect` (the server does the same).
func dsnFromEnvironment() (string, error) {
	if dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_SENTRY_DSN")); dsn != "" {
		return dsn, nil
	}
	path := strings.TrimSpace(os.Getenv("PAPERBOAT_SENTRY_DSN_FILE"))
	if path == "" {
		return "", nil
	}
	file, err := os.Open(path)
	if err != nil {
		return "", errors.New("PAPERBOAT_SENTRY_DSN_FILE cannot be read")
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 4097))
	if err != nil || len(data) > 4096 {
		return "", errors.New("PAPERBOAT_SENTRY_DSN_FILE must be a readable file of at most 4 KiB")
	}
	dsn := strings.TrimSpace(string(data))
	if dsn == "" { // never the built-in address instead of the one that was meant
		return "", errors.New("the file PAPERBOAT_SENTRY_DSN_FILE names is empty")
	}
	return dsn, nil
}

func firstNonempty(value, fallback string) string {
	if value = strings.TrimSpace(value); value != "" {
		return value
	}
	return strings.TrimSpace(fallback)
}

var regionPattern = lazyre.New(`^[a-z][a-z0-9-]{0,23}$`)
var instancePattern = lazyre.New(`^slot-(0[1-9]|[1-5][0-9]|6[0-4])$`)
var releasePattern = lazyre.New(`^[A-Za-z0-9_.:-]{1,128}$`)

func fleetEnvironment() (string, string, error) {
	region, instance := strings.TrimSpace(os.Getenv("PAPERBOAT_SENTRY_REGION")), strings.TrimSpace(os.Getenv("PAPERBOAT_SENTRY_INSTANCE"))
	if region == "" && instance == "" {
		return "", "", nil
	}
	if !regionPattern.MatchString(region) || !instancePattern.MatchString(instance) {
		return "", "", errors.New("PAPERBOAT_SENTRY_REGION and PAPERBOAT_SENTRY_INSTANCE must be supplied together with valid hosted deployment values")
	}
	return region, instance, nil
}

func optionalBool(name string, fallback bool) (bool, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return false, errors.New(name + " must be a boolean")
	}
	return value, nil
}

// nodePattern is the registered node id: nothing personal, only the fleet's own identifier.
var nodePattern = lazyre.New(`^node_[0-9a-f-]{36}$`)

// NodeNameEnv names the node an operator reads (europe-helsinki-1: the first label of its server name,
// <ID>.<zone>); pbh sets it for the relay and edge it starts, a server's deployment for the server.
const NodeNameEnv = "PAPERBOAT_SENTRY_NODE_NAME"

// nodeNamePattern is one DNS label: an operator's free-text self-hosted name is never sent.
var nodeNamePattern = lazyre.New(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

var installationPattern = lazyre.New(`^installation-[0-9a-f]{16}$`)

// NewInstallation is a random installation number: it tells the reports of two machines apart and means nothing else.
func NewInstallation() string {
	var raw [8]byte
	if _, err := io.ReadFull(entropy, raw[:]); err != nil {
		return ""
	}
	return "installation-" + hex.EncodeToString(raw[:])
}

// ValidInstallation reports whether value is an installation number.
func ValidInstallation(value string) bool { return installationPattern.MatchString(value) }

// NodeName is the optional node name from NodeNameEnv, the node_name tag of every event, log and metric; a value that
// is not one DNS label is ignored.
func NodeName() string {
	if name := strings.TrimSpace(os.Getenv(NodeNameEnv)); nodeNamePattern.MatchString(name) {
		return name
	}
	return ""
}

// nodeFromEnvironment reads the optional PAPERBOAT_SENTRY_NODE. A value that is not a node id is ignored with a
// warning: it must never keep a service from starting.
func nodeFromEnvironment() string {
	node := strings.TrimSpace(os.Getenv("PAPERBOAT_SENTRY_NODE"))
	if node == "" {
		return ""
	}
	if !nodePattern.MatchString(node) {
		fmt.Fprintln(os.Stderr, "warning: PAPERBOAT_SENTRY_NODE is not a node id; the node tag is off")
		return ""
	}
	return node
}

// fleet is region, instance and optionally node and node name; each of the last two is its own optional tag.
func addFleetAttributes(attrs map[string]attribute.Value, fleet []string) {
	if len(fleet) >= 2 && fleet[0] != "" && fleet[1] != "" {
		attrs["region"] = attribute.StringValue(fleet[0])
		attrs["instance"] = attribute.StringValue(fleet[1])
	}
	if len(fleet) >= 3 && fleet[2] != "" {
		attrs["node"] = attribute.StringValue(fleet[2])
	}
	if len(fleet) >= 4 && fleet[3] != "" {
		attrs["node_name"] = attribute.StringValue(fleet[3])
	}
}
func addFleetTags(tags map[string]string, fleet []string) {
	if len(fleet) >= 2 && fleet[0] != "" && fleet[1] != "" {
		tags["region"], tags["instance"] = fleet[0], fleet[1]
	}
	if len(fleet) >= 3 && fleet[2] != "" {
		tags["node"] = fleet[2]
	}
	if len(fleet) >= 4 && fleet[3] != "" {
		tags["node_name"] = fleet[3]
	}
}
func optionalRate(name string, fallback float64) (float64, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil || value < 0 || value > 1 {
		return 0, errors.New(name + " must be between 0 and 1")
	}
	return value, nil
}

func options(component, release, dsn string, transport sentry.Transport) sentry.ClientOptions {
	return sentry.ClientOptions{
		Dsn: dsn, Release: release, Transport: transport, DisableTelemetryBuffer: true,
		AttachStacktrace: false, EnableTracing: false, TracesSampleRate: 0,
		MaxBreadcrumbs: 0, DataCollection: &sentry.DataCollection{UserInfo: sentry.Set(false), Cookies: &sentry.KeyValueCollectionBehavior{Mode: sentry.CollectionOff}, HTTPHeaders: &sentry.HeaderCollectionConfig{Request: &sentry.KeyValueCollectionBehavior{Mode: sentry.CollectionOff}, Response: &sentry.KeyValueCollectionBehavior{Mode: sentry.CollectionOff}}, HTTPBodies: []sentry.BodyType{}, QueryParams: &sentry.KeyValueCollectionBehavior{Mode: sentry.CollectionOff}},
		Integrations: func([]sentry.Integration) []sentry.Integration { return nil },
		BeforeSend: func(event *sentry.Event, _ *sentry.EventHint) *sentry.Event {
			return sanitize(event, component, release)
		},
		BeforeSendLog:    func(log *sentry.Log) *sentry.Log { return sanitizeLog(log, component, release, "") },
		BeforeSendMetric: func(metric *sentry.Metric) *sentry.Metric { return sanitizeMetric(metric, component, release, "") },
		BeforeSendTransaction: func(event *sentry.Event, _ *sentry.EventHint) *sentry.Event {
			return sanitizeTransaction(event, component, release, "")
		},
	}
}

func sanitizeLog(log *sentry.Log, component, release, environment string, fleet ...string) *sentry.Log {
	if log == nil {
		return nil
	}
	operation := attributeString(log.Attributes, "operation")
	outcome := attributeString(log.Attributes, "outcome")
	code := attributeString(log.Attributes, "code")
	reference := attributeString(log.Attributes, "support_reference")
	if !operations[operation] || !outcomes[outcome] || !codes[code] || (reference != "" && !validReference(reference)) {
		return nil
	}
	stage := attributeString(log.Attributes, "stage")
	cause := attributeString(log.Attributes, "cause")
	errorType := attributeString(log.Attributes, "error_type")
	correlationID := attributeString(log.Attributes, "correlation_id")
	errorChain := attributeString(log.Attributes, "error_chain")
	errno := attributeString(log.Attributes, "errno")
	httpStatus := attributeString(log.Attributes, "http_status")
	sourceFile := attributeString(log.Attributes, "source_file")
	sourceFunction := attributeString(log.Attributes, "source_function")
	sourceLine := attributeString(log.Attributes, "source_line")
	if (reference != "" && !validReference(reference)) || (correlationID != "" && (!validReference(correlationID) || correlationID != reference)) {
		return nil
	}
	if stage != "" || cause != "" || errorType != "" {
		if !validStage(stage) || !validCause(cause) || !validErrorType(errorType) || outcome != "failed" && outcome != "canceled" && outcome != "rejected" {
			return nil
		}
	}
	if errorChain != "" && !validTypeChain(errorChain) || errno != "" && !validErrno(errno) || httpStatus != "" && !validHTTPStatus(httpStatus) {
		return nil
	}
	if sourceFile != "" && !ValidSourceFile(sourceFile) || sourceFunction != "" && !validSourceFunction(sourceFunction) || sourceLine != "" && !validErrno(sourceLine) {
		return nil
	}
	if sourceFile != "" || sourceFunction != "" || sourceLine != "" {
		if sourceFile == "" || sourceFunction == "" || sourceLine == "" {
			return nil
		}
	}
	level, severity := sentry.LogLevelInfo, sentry.LogSeverityInfo
	if outcome == "failed" {
		level, severity = sentry.LogLevelError, sentry.LogSeverityError
	} else if outcome == "rejected" {
		level, severity = sentry.LogLevelWarn, sentry.LogSeverityWarning
	}
	attrs := map[string]attribute.Value{"component": attribute.StringValue(component), "sentry.release": attribute.StringValue(release), "sentry.environment": attribute.StringValue(environment), "operation": attribute.StringValue(operation), "outcome": attribute.StringValue(outcome), "code": attribute.StringValue(code), "support_reference": attribute.StringValue(reference)}
	if check := lifecycles[operation]; check != nil {
		retry, lifecycleSeverity, ok := check(code, outcome)
		if !ok {
			return nil
		}
		attrs["retry"] = attribute.StringValue(retry)
		switch lifecycleSeverity {
		case "warn":
			level, severity = sentry.LogLevelWarn, sentry.LogSeverityWarning
		case "debug":
			level, severity = sentry.LogLevelDebug, sentry.LogSeverityDebug
		}
	}
	if reference != "" {
		attrs["correlation_id"] = attribute.StringValue(reference)
	}
	if stage != "" {
		attrs["stage"] = attribute.StringValue(stage)
		attrs["name"] = attribute.StringValue(failureName(component, stage))
		attrs["cause"] = attribute.StringValue(cause)
		attrs["error_type"] = attribute.StringValue(errorType)
	}
	for key, value := range map[string]string{"error_chain": errorChain, "errno": errno, "http_status": httpStatus, "source_file": sourceFile, "source_function": sourceFunction, "source_line": sourceLine} {
		if value != "" {
			attrs[key] = attribute.StringValue(value)
		}
	}
	if message := redact.ExportErrorText(attributeString(log.Attributes, "error_message")); message != "" {
		attrs["error_message"] = attribute.StringValue(message)
	}
	addFleetAttributes(attrs, fleet)
	return &sentry.Log{Timestamp: log.Timestamp, TraceID: log.TraceID, SpanID: log.SpanID, Level: level, Severity: severity, Body: "paperboat.operation", Attributes: attrs}
}
func sanitizeMetric(metric *sentry.Metric, component, release, environment string, fleet ...string) *sentry.Metric {
	if metric == nil {
		return nil
	}
	switch value := metric.Value.AsInterface().(type) {
	case int64:
	case float64:
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return nil
		}
	default:
		return nil
	}
	spec, ok := metricCatalog[metric.Name]
	if !ok || metric.Type != spec.kind {
		return nil
	}
	attrs := map[string]attribute.Value{"component": attribute.StringValue(component), "sentry.release": attribute.StringValue(release), "sentry.environment": attribute.StringValue(environment)}
	addFleetAttributes(attrs, fleet)
	seen := map[string]bool{}
	for key, value := range metric.Attributes {
		if key == "component" || key == "region" || key == "instance" || key == "node" || key == "node_name" || strings.HasPrefix(key, "sentry.") {
			continue
		}
		allowed, ok := spec.labels[key]
		if !ok {
			return nil
		}
		text, ok := value.AsInterface().(string)
		if !ok || !allowed[text] || seen[key] {
			return nil
		}
		seen[key] = true
		attrs[key] = attribute.StringValue(text)
	}
	if len(seen) != len(spec.labels) {
		return nil
	}
	copy := *metric
	copy.Attributes = attrs
	copy.Unit = ""
	if metric.Name == "paperboat.operation.duration" {
		copy.Unit = sentry.UnitSecond
	}
	copy.TraceID = sentry.TraceID{}
	copy.SpanID = sentry.SpanID{}
	return &copy
}
func sanitizeTransaction(event *sentry.Event, component, release, environment string, fleet ...string) *sentry.Event {
	if event == nil || !operations[event.Transaction] {
		return nil
	}
	tags := map[string]string{"component": component, "operation": event.Transaction}
	addFleetTags(tags, fleet)
	for _, key := range []string{"outcome", "code"} {
		value := event.Tags[key]
		if key == "outcome" && !outcomes[value] || key == "code" && !codes[value] {
			return nil
		}
		tags[key] = value
	}
	if stage := event.Tags["stage"]; stage != "" {
		cause, errorType := event.Tags["cause"], event.Tags["error_type"]
		if !validStage(stage) || !validCause(cause) || !validErrorType(errorType) {
			return nil
		}
		tags["stage"], tags["cause"], tags["error_type"] = stage, cause, errorType
	}
	reference, correlationID := event.Tags["support_reference"], event.Tags["correlation_id"]
	if reference != "" {
		if !validReference(reference) || correlationID != "" && (!validReference(correlationID) || correlationID != reference) {
			return nil
		}
		tags["support_reference"], tags["correlation_id"] = reference, reference
	}
	for _, key := range []string{"error_chain", "errno", "http_status", "source_file", "source_function", "source_line"} {
		value := event.Tags[key]
		if value == "" {
			continue
		}
		valid := false
		switch key {
		case "error_chain":
			valid = validTypeChain(value)
		case "errno", "source_line":
			valid = validErrno(value)
		case "http_status":
			valid = validHTTPStatus(value)
		case "source_file":
			valid = ValidSourceFile(value)
		case "source_function":
			valid = validSourceFunction(value)
		}
		if !valid {
			return nil
		}
		tags[key] = value
	}
	for _, group := range [][]string{{"source_file", "source_function", "source_line"}} {
		present := 0
		for _, key := range group {
			if tags[key] != "" {
				present++
			}
		}
		if present != 0 && present != len(group) {
			return nil
		}
	}
	contexts := map[string]sentry.Context{}
	if trace, ok := event.Contexts["trace"]; ok {
		clean := sentry.Context{"op": "paperboat." + event.Transaction}
		if tags["outcome"] == "canceled" {
			clean["status"] = "cancelled"
		} else if tags["outcome"] == "failed" || tags["outcome"] == "rejected" {
			clean["status"] = "internal_error"
		} else {
			clean["status"] = "ok"
		}
		if value, ok := trace["trace_id"].(sentry.TraceID); ok && value != (sentry.TraceID{}) {
			clean["trace_id"] = value
		}
		if value, ok := trace["span_id"].(sentry.SpanID); ok && value != (sentry.SpanID{}) {
			clean["span_id"] = value
		}
		if value, ok := trace["parent_span_id"].(sentry.SpanID); ok && value != (sentry.SpanID{}) {
			clean["parent_span_id"] = value
		}
		contexts["trace"] = clean
	}
	return &sentry.Event{EventID: event.EventID, Timestamp: event.Timestamp, StartTime: event.StartTime, Type: "transaction", Transaction: event.Transaction, TransactionInfo: &sentry.TransactionInfo{Source: sentry.SourceCustom}, Platform: "go", Release: release, Environment: environment, Tags: tags, Contexts: contexts}
}
func attributeString(values map[string]attribute.Value, key string) string {
	value, ok := values[key]
	if !ok {
		return ""
	}
	text, _ := value.AsInterface().(string)
	return text
}

type metricSpec struct {
	kind   sentry.MetricType
	labels map[string]map[string]bool
}

func values(items ...string) map[string]bool {
	out := map[string]bool{}
	for _, item := range items {
		out[item] = true
	}
	return out
}

var operationLabels = map[string]map[string]bool{"operation": operations, "outcome": outcomes, "code": codes}
var metricCatalog = map[string]metricSpec{
	"paperboat.operation.count": {sentry.MetricTypeCounter, operationLabels}, "paperboat.operation.duration": {sentry.MetricTypeDistribution, operationLabels},
	"paperboat_reporting_errors_dropped_total_snapshot": {sentry.MetricTypeGauge, nil}, "paperboat_reporting_logs_dropped_total_snapshot": {sentry.MetricTypeGauge, nil}, "paperboat_reporting_metrics_dropped_total_snapshot": {sentry.MetricTypeGauge, nil}, "paperboat_reporting_traces_dropped_total_snapshot": {sentry.MetricTypeGauge, nil},
	"paperboat_reporting_signal_enabled": {sentry.MetricTypeGauge, map[string]map[string]bool{"signal": values("errors", "logs", "metrics", "traces")}},
}

var operations = values("relay_admission", "relay_session", "relay_service", "service_lifecycle", "dependency_health", "control_reconcile", "connector_admission", "connector_attach", "connector_stream", "usage_delivery", "capacity", "backlog")
var codes = values("control_request_failed", "ready", "ok", "internal", "invalid", "unauthorized", "capacity", "unavailable", "timeout", "shutdown", "recovered", "service_failed", "service_setup_failed", "service_start_failed", "process_panic", "report_test", "internal_failure", "http_server_error", logCode)

// Observe emits a bounded fixed-cardinality operation log, trace, and counter.
func (r *Reporter) Observe(ctx context.Context, operation, outcome, code, reference string, duration time.Duration) {
	if check := lifecycles[operation]; check != nil {
		if _, _, ok := check(code, outcome); !ok {
			return
		}
	}
	if !operations[operation] || !outcomes[outcome] || !codes[code] {
		return
	}
	if reference != "" && !validReference(reference) {
		return
	}
	if !r.beginSubmit() {
		return
	}
	defer r.fence.End()
	ctx = sentry.SetHubOnContext(ctx, r.hub)
	if r.traces && r.permit(&r.tracesSent, &r.droppedTraces, maxTraces) {
		span := sentry.StartSpan(ctx, "paperboat."+operation, sentry.WithTransactionName(operation))
		ctx = span.Context()
		r.emitSignals(ctx, operation, outcome, code, reference, duration)
		span.Status = spanStatus(outcome)
		span.SetTag("component", r.component)
		span.SetTag("operation", operation)
		span.SetTag("outcome", outcome)
		span.SetTag("code", code)
		if reference != "" {
			span.SetTag("support_reference", reference)
		}
		span.Finish()
		return
	}
	r.emitSignals(ctx, operation, outcome, code, reference, duration)
}

func (r *Reporter) emitSignals(ctx context.Context, operation, outcome, code, reference string, duration time.Duration) {
	if r.logs && r.permit(&r.logsSent, &r.droppedLogs, maxLogs) {
		entry := sentry.NewLogger(ctx).Info()
		if outcome == "failed" {
			entry = sentry.NewLogger(ctx).Error()
		}
		entry.String("component", r.component).String("operation", operation).String("outcome", outcome).String("code", code).String("support_reference", reference).Emit("paperboat.operation")
	}
	items := uint32(1)
	if duration >= 0 {
		items++
	}
	if r.metrics && r.permitN(&r.metricsSent, &r.droppedMetrics, maxDetailMetrics, items) {
		meter := sentry.NewMeter(ctx)
		meter.SetAttributes(attribute.String("component", r.component), attribute.String("operation", operation), attribute.String("outcome", outcome), attribute.String("code", code))
		meter.Count("paperboat.operation.count", 1)
		if duration >= 0 {
			meter.Distribution("paperboat.operation.duration", duration.Seconds(), sentry.WithUnit(sentry.UnitSecond))
		}
	}
}

func (r *Reporter) permitN(counter *atomic.Uint32, dropped *atomic.Uint64, limit, count uint32) bool {
	return r.permitCount(counter, dropped, limit, count)
}

func (r *Reporter) permit(counter *atomic.Uint32, dropped *atomic.Uint64, limit uint32) bool {
	return r.permitCount(counter, dropped, limit, 1)
}

func (r *Reporter) permitCount(counter *atomic.Uint32, dropped *atomic.Uint64, limit, count uint32) bool {
	r.quotaMu.Lock()
	defer r.quotaMu.Unlock()
	if r.window.Roll(time.Now()) {
		r.sent.Store(0)
		r.logsSent.Store(0)
		r.metricsSent.Store(0)
		r.tracesSent.Store(0)
	}
	current := counter.Load()
	if count > limit || current > limit-count {
		dropped.Add(uint64(count))
		return false
	}
	counter.Store(current + count)
	return true
}

// ExportDrops publishes cumulative local rate-limit drops without recursive accounting.
func (r *Reporter) ExportDrops(ctx context.Context) {
	if r == nil || !r.enabled || !r.metrics {
		return
	}
	if !r.beginSubmit() {
		return
	}
	defer r.fence.End()
	ctx = sentry.SetHubOnContext(ctx, r.hub)
	meter := sentry.NewMeter(ctx)
	meter.SetAttributes(attribute.String("component", r.component))
	meter.Gauge("paperboat_reporting_logs_dropped_total_snapshot", float64(r.droppedLogs.Load()))
	meter.Gauge("paperboat_reporting_metrics_dropped_total_snapshot", float64(r.droppedMetrics.Load()))
	meter.Gauge("paperboat_reporting_errors_dropped_total_snapshot", float64(r.droppedErrors.Load()))
	meter.Gauge("paperboat_reporting_traces_dropped_total_snapshot", float64(r.droppedTraces.Load()))
	for signal, enabled := range map[string]bool{"errors": true, "logs": r.logs, "metrics": r.metrics, "traces": r.traces} {
		value := 0.0
		if enabled {
			value = 1
		}
		meter.SetAttributes(attribute.String("component", r.component), attribute.String("signal", signal))
		meter.Gauge("paperboat_reporting_signal_enabled", value)
	}
}

type Snapshot struct {
	Name, Kind string
	Value      float64
	Labels     map[string]string
}

// MetricSnapshots validates a complete cumulative snapshot and rotates through it so
// a large stable series set cannot starve its tail.
func (r *Reporter) MetricSnapshots(ctx context.Context, snapshots []Snapshot) {
	if r == nil || !r.enabled || !r.metrics || len(snapshots) == 0 {
		return
	}
	if !r.beginSubmit() {
		return
	}
	defer r.fence.End()
	valid := make([]Snapshot, 0, len(snapshots))
	for _, snapshot := range snapshots {
		if r.validSnapshot(snapshot) {
			valid = append(valid, snapshot)
		}
	}
	if len(valid) == 0 {
		return
	}
	count := len(valid)
	if count > maxSnapshots {
		count = maxSnapshots
	}
	start := int(r.snapshotCursor.Add(uint64(count))-uint64(count)) % len(valid)
	for i := 0; i < count; i++ {
		r.emitSnapshot(ctx, valid[(start+i)%len(valid)])
	}
}

func (r *Reporter) validSnapshot(snapshot Snapshot) bool {
	name, kind, value, labels := snapshot.Name, snapshot.Kind, snapshot.Value, snapshot.Labels
	outputName := name
	if kind == "counter" {
		outputName += "_snapshot"
	} else if kind == "histogram_sum" {
		outputName += "_sum_snapshot"
	} else if kind == "histogram_count" {
		outputName += "_count_snapshot"
	} else if kind != "gauge" {
		return false
	}
	spec, valid := metricCatalog[outputName]
	return !math.IsNaN(value) && !math.IsInf(value, 0) && valid && spec.kind == sentry.MetricTypeGauge && validLabels(spec.labels, labels)
}
func (r *Reporter) emitSnapshot(ctx context.Context, snapshot Snapshot) {
	name, kind, value, labels := snapshot.Name, snapshot.Kind, snapshot.Value, snapshot.Labels
	ctx = sentry.SetHubOnContext(ctx, r.hub)
	meter := sentry.NewMeter(ctx)
	attrs := []attribute.Builder{attribute.String("component", r.component)}
	for key, label := range labels {
		if safeToken(key) != key || safeToken(label) != label {
			return
		}
		attrs = append(attrs, attribute.String(key, label))
	}
	meter.SetAttributes(attrs...)
	switch kind {
	case "counter":
		meter.Gauge(name+"_snapshot", value)
	case "gauge":
		meter.Gauge(name, value)
	case "histogram_sum":
		meter.Gauge(name+"_sum_snapshot", value)
	case "histogram_count":
		meter.Gauge(name+"_count_snapshot", value)
	}
}
func validLabels(expected map[string]map[string]bool, labels map[string]string) bool {
	if len(expected) != len(labels) {
		return false
	}
	for key, value := range labels {
		allowed, ok := expected[key]
		if !ok || !allowed[value] {
			return false
		}
	}
	return true
}

// ControlTrace starts telemetry for a Paperboat-owned control request. Its support
// reference is always generated; sentry-trace is optional and baggage is never returned.
func (r *Reporter) ControlTrace(ctx context.Context, operation string) (string, string, func(string, string)) {
	reference := SupportReference(ctx)
	if reference == "" {
		reference = Reference()
	}
	if !operations[operation] || !r.beginSubmit() {
		return "", reference, func(string, string) {}
	}
	defer r.fence.End()
	started := time.Now()
	ctx = sentry.SetHubOnContext(ctx, r.hub)
	var span *sentry.Span
	if r.traces && r.permit(&r.tracesSent, &r.droppedTraces, maxTraces) {
		span = sentry.StartSpan(ctx, "paperboat."+operation, sentry.WithTransactionName(operation))
		ctx = span.Context()
		span.SetTag("component", r.component)
		span.SetTag("operation", operation)
		span.SetTag("support_reference", reference)
	}
	return func() string {
			if span != nil {
				return span.ToSentryTrace()
			}
			return ""
		}(), reference, func(outcome, code string) {
			if !outcomes[outcome] || !codes[code] || !r.beginSubmit() {
				return
			}
			defer r.fence.End()
			if span != nil {
				span.SetTag("outcome", outcome)
				span.SetTag("code", code)
				span.Status = spanStatus(outcome)
				span.Finish()
			}
			if code == "control_request_failed" {
				// ObserveFailure owns the local event, SDK log and count. This closure
				// retains the trace and one duration item without duplicating those signals.
				if r.metrics && r.permit(&r.metricsSent, &r.droppedMetrics, maxDetailMetrics) {
					meter := sentry.NewMeter(ctx)
					meter.SetAttributes(attribute.String("component", r.component), attribute.String("operation", operation), attribute.String("outcome", outcome), attribute.String("code", code))
					meter.Distribution("paperboat.operation.duration", time.Since(started).Seconds(), sentry.WithUnit(sentry.UnitSecond))
				}
			} else {
				r.emitSignals(ctx, operation, outcome, code, reference, time.Since(started))
			}
		}
}

func spanStatus(outcome string) sentry.SpanStatus {
	switch outcome {
	case "canceled":
		return sentry.SpanStatusCanceled
	case "failed", "rejected":
		return sentry.SpanStatusInternalError
	default:
		return sentry.SpanStatusOK
	}
}

func (r *Reporter) Close() { r.CloseContext(context.Background()) }

var entropy = rand.Reader

var supportReferencePattern = lazyre.New(`^support_[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func Reference() string {
	var raw [16]byte
	if _, err := io.ReadFull(entropy, raw[:]); err != nil {
		return ""
	}
	raw[6] = raw[6]&0x0f | 0x40
	raw[8] = raw[8]&0x3f | 0x80
	encoded := hex.EncodeToString(raw[:])
	return "support_" + encoded[:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:]
}

func validReference(value string) bool {
	return supportReferencePattern.MatchString(value)
}

func stack(skip int) *sentry.Stacktrace {
	pcs := make([]uintptr, 32)
	n := runtime.Callers(skip+2, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	result := &sentry.Stacktrace{}
	for len(result.Frames) < 24 {
		frame, more := frames.Next()
		result.Frames = append(result.Frames, safeFrame(sentry.Frame{Function: frame.Function, Filename: frame.File, Lineno: frame.Line}))
		if !more {
			break
		}
	}
	return result
}

func safeToken(value string) string {
	if value == "" {
		return ""
	}
	if len(value) > 128 {
		value = value[:128]
	}
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-()", r) {
			return r
		}
		return '_'
	}, value)
}

func safeFrame(frame sentry.Frame) sentry.Frame {
	name := strings.ReplaceAll(frame.Function, "\\", "/")
	if slash := strings.LastIndexByte(name, '/'); slash >= 0 {
		name = name[slash+1:]
	}
	module, function := safeToken(frame.Module), name
	if dot := strings.IndexByte(name, '.'); dot >= 0 {
		module, function = name[:dot], name[dot+1:]
	}
	return sentry.Frame{
		Filename: SafeSourceFile(frame.Filename), Module: safeToken(module), Function: safeToken(function),
		Lineno: frame.Lineno, InApp: true,
	}
}

func sanitize(event *sentry.Event, component, release string) *sentry.Event {
	return sanitizeEnvironment(event, component, release, "")
}
func sanitizeEnvironment(event *sentry.Event, component, release, environment string, fleet ...string) *sentry.Event {
	if event == nil {
		return nil
	}
	stage, code := event.Tags["stage"], event.Tags["code"]
	cause, errorType := event.Tags["cause"], event.Tags["error_type"]
	operation, outcome := event.Tags["operation"], event.Tags["outcome"]
	// A streak's recovery (Reporter.captureRecovery) is its failure event again at info level with outcome success.
	recovery := outcome == "success" && event.Level == sentry.LevelInfo && len(event.Exception) > 0 && event.Tags["code"] != logCode
	reference, correlationID := event.Tags["support_reference"], event.Tags["correlation_id"]
	errorChain, errno, httpStatus := event.Tags["error_chain"], event.Tags["errno"], event.Tags["http_status"]
	sourceFile, sourceFunction, sourceLine := event.Tags["source_file"], event.Tags["source_function"], event.Tags["source_line"]
	if !operations[operation] || !outcomes[outcome] || !validStage(stage) || !codes[code] || !validCause(cause) || !validErrorType(errorType) || !validReference(reference) || correlationID != "" && (!validReference(correlationID) || correlationID != reference) || outcome != "failed" && outcome != "canceled" && outcome != "rejected" && !recovery {
		return nil
	}
	if errorChain != "" && !validTypeChain(errorChain) || errno != "" && !validErrno(errno) || httpStatus != "" && !validHTTPStatus(httpStatus) {
		return nil
	}
	if sourceFile != "" && !ValidSourceFile(sourceFile) || sourceFunction != "" && !validSourceFunction(sourceFunction) || sourceLine != "" && !validErrno(sourceLine) {
		return nil
	}
	if sourceFile != "" || sourceFunction != "" || sourceLine != "" {
		if sourceFile == "" || sourceFunction == "" || sourceLine == "" {
			return nil
		}
	}
	level, message := sentry.LevelError, "paperboat service failure"
	if outcome == "canceled" {
		level = sentry.LevelInfo
	} else if outcome == "rejected" {
		level = sentry.LevelWarning
	} else if recovery {
		level, message = sentry.LevelInfo, "paperboat service recovered"
	}
	// A recovery keeps its failure's exception and stack, so it lands in the failure's issue.
	withException := outcome == "failed" || recovery
	clean := &sentry.Event{
		EventID: event.EventID, Timestamp: event.Timestamp, Platform: "go",
		Level: level, Message: message, Release: release, Environment: environment,
		Tags: map[string]string{
			"component": safeToken(component), "operation": operation, "stage": stage,
			"name": failureName(component, stage), "code": code, "cause": cause, "error_type": errorType,
			"outcome": outcome, "support_reference": reference, "correlation_id": reference,
		},
	}
	suppressed := event.Tags["suppressed_events"]
	if !validErrno(suppressed) {
		suppressed = ""
	}
	for key, value := range map[string]string{"error_chain": errorChain, "errno": errno, "http_status": httpStatus, "source_file": sourceFile, "source_function": sourceFunction, "source_line": sourceLine, "suppressed_events": suppressed} {
		if value != "" {
			clean.Tags[key] = value
		}
	}
	if withException {
		clean.Exception = []sentry.Exception{{Type: code, Value: cause, Stacktrace: &sentry.Stacktrace{Frames: []sentry.Frame{}}}}
	}
	addFleetTags(clean.Tags, fleet)
	for _, exception := range event.Exception {
		if !withException {
			break
		}
		if exception.Stacktrace == nil {
			continue
		}
		trace := &sentry.Stacktrace{Frames: make([]sentry.Frame, 0, len(exception.Stacktrace.Frames))}
		for _, frame := range exception.Stacktrace.Frames {
			trace.Frames = append(trace.Frames, safeFrame(frame))
		}
		clean.Exception = []sentry.Exception{{Type: code, Value: cause, Stacktrace: trace}}
	}
	if message := redact.ExportErrorText(event.Tags["error_message"]); message != "" {
		clean.Tags["error_message"] = message
	}
	if code == logCode {
		FinishLogEvent(clean, event)
	}
	return clean
}
