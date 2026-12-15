package edgehttp

import (
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// unservedPerSecond bounds the preview_unserved lines: visitors choose the names, so the log must not grow with them.
const unservedPerSecond = 20

var unserved struct {
	sync.Mutex
	second int64
	lines  int
}

// logUnserved records why a visitor of a name under our domains was not served (or how its holder lookup went). The
// name is logged as a short digest, enough to match a probe's own names.
func logUnserved(stage, host string, attrs ...any) {
	now := time.Now().Unix()
	unserved.Lock()
	if unserved.second != now {
		unserved.second, unserved.lines = now, 0
	}
	unserved.lines++
	over := unserved.lines > unservedPerSecond
	unserved.Unlock()
	if over {
		return
	}
	head := []any{"stage", stage}
	if host != "" { // the error page alone does not know the name: no digest of an empty one
		digest := sha256.Sum256([]byte(host))
		head = append(head, "name", hex.EncodeToString(digest[:6]))
	}
	slog.Info("preview_unserved", append(head, attrs...)...)
}

// forwardedSample bounds the preview_forwarded lines; the unserved budget stays for real failures.
var forwardedSample = &sampledLog{limit: unservedPerSecond}

// logForwarded records that this node passed a visitor of host on to the nodes holding it (best first). The node that
// takes the visitor mints the reference and logs it, and the visitor's page names that node, so a reference seen on a
// probe pinned to this edge is found here by name digest and time, then on the holder by reference.
func logForwarded(host string, holders []string) {
	ok, suppressed := forwardedSample.allow(time.Now())
	if !ok {
		return
	}
	digest := sha256.Sum256([]byte(host))
	slog.Info("preview_forwarded", "node", currentNode(), "node_id", currentNodeID(), "name", hex.EncodeToString(digest[:6]), "holders", strings.Join(holders, ","), "suppressed", suppressed)
}

// syncAge is how old the authority's ingress snapshot is, in milliseconds; -1 when it cannot say.
func syncAge(authority any) int64 {
	if aged, ok := authority.(interface{ SnapshotAge() time.Duration }); ok {
		if age := aged.SnapshotAge(); age >= 0 {
			return age.Milliseconds()
		}
	}
	return -1
}

// callSites names the few nearest callers of the error page, past the page writers themselves, as file:line.
func callSites() string {
	var pcs [12]uintptr
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs[:])])
	var sites []string
	for len(sites) < 3 {
		frame, more := frames.Next()
		if file := filepath.Base(frame.File); file != "errorpage.go" && file != "unserved_log.go" {
			sites = append(sites, file+":"+strconv.Itoa(frame.Line))
		}
		if !more {
			break
		}
	}
	return strings.Join(sites, " ")
}
