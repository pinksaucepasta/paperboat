package installation

import (
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
)

// The pbh of every machine of the installation asks at UpdatePath what to do, signed (sign.go), once a minute and every few
// seconds while it works on a task. The server decides the order; a machine only ever does its own part. The machine that runs the
// server also says what the server cannot know: the newest release, and whether there is room for a second server.
const (
	UpdatePath      = "/v1/selfhost/installation/update"
	UpdateStartPath = "/v1/selfhost/installation/update/start"
)

// UpdateReport is one machine's question.
type UpdateReport struct {
	Version string `json:"version"`
	// Server is set on the machine that runs the server.
	Server *UpdateServer `json:"server,omitempty"`
	// Task is the task this machine works on or has just ended. It is sent until the server answers.
	Task *TaskReport `json:"task,omitempty"`
}

// UpdateServer is what the server's machine knows about the next update.
type UpdateServer struct {
	Channel   string `json:"channel"`             // stable or next
	Available string `json:"available,omitempty"` // the newest signed release of its channel
	// ImagesProblem says why the images of Available cannot be fetched; empty when they can.
	ImagesProblem string `json:"images_problem,omitempty"`
	Room          Room   `json:"room"`
	HoldSeconds   int    `json:"hold_seconds"`  // how long each step of an update is watched
	TrafficSteps  int    `json:"traffic_steps"` // in how many steps the new server takes over, the one to 100% too
}

// Room is what a second server beside the present one needs, and what is free.
type Room struct {
	MemoryNeeded uint64 `json:"memory_needed"`
	MemoryFree   uint64 `json:"memory_free"`
	DiskNeeded   uint64 `json:"disk_needed"`
	DiskFree     uint64 `json:"disk_free"`
}

// ErrNoDisk is a machine without room for the images of a new version: a short stop does not help.
var ErrNoDisk = errors.New("there is not enough free disk space for the new version")

// The states of a task.
const (
	TaskRunning    = "running"
	TaskSucceeded  = "succeeded"
	TaskRolledBack = "rolled_back" // the version before runs again
	TaskFailed     = "failed"
)

type TaskReport struct {
	ID               string `json:"id"`
	State            string `json:"state"`
	Detail           string `json:"detail,omitempty"`
	SupportReference string `json:"support_reference,omitempty"`
}

// The kinds of a task.
const (
	TaskBackup = "backup"
	TaskUpdate = "update"
)

type UpdateTask struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Version string `json:"version"`
	// ShortStop: the server is stopped before the new one starts, because there is no room for two.
	ShortStop bool `json:"short_stop,omitempty"`
}

// UpdateAnswer is what a machine is to do now, and the running or last update.
type UpdateAnswer struct {
	Task *UpdateTask `json:"task,omitempty"`
	Run  *UpdateRun  `json:"run,omitempty"`
	// Tracker is for the server's machine: the one its database has to let in, nil without one.
	Tracker *TrackerMachine `json:"tracker,omitempty"`
}

// UpdateStart is `pbh update` on the server’s machine. The same RunID never starts a second update.
type UpdateStart struct {
	RunID     string `json:"run_id"`
	Version   string `json:"version"`
	ShortStop bool   `json:"short_stop,omitempty"`
}

// UpdateRun is one update of the installation, as the Updates page and pbh show it.
type UpdateRun struct {
	RunID       string       `json:"run_id"`
	Version     string       `json:"version"`
	State       string       `json:"state"` // running, failed, done or stopped
	StartedAt   time.Time    `json:"started_at"`
	FinishedAt  *time.Time   `json:"finished_at,omitempty"`
	Steps       []UpdateStep `json:"steps"`
	CanRetry    bool         `json:"can_retry"`
	CanContinue bool         `json:"can_continue"`
}

type UpdateStep struct {
	Part    string `json:"part"`
	Region  string `json:"region,omitempty"`
	Name    string `json:"name"`
	State   string `json:"state"`             // waiting, running, updated, failed or skipped
	Version string `json:"version,omitempty"` // what runs there now
	Message string `json:"message,omitempty"`
}

// Validate bounds what a machine sent.
func (r UpdateReport) Validate() error {
	bad := errors.New("the machine's update report is invalid")
	if r.Version == "" || !line(r.Version, 64) {
		return bad
	}
	if s := r.Server; s != nil && (s.Available != "" && !releaseindex.IsVersion(s.Available) || s.Channel != releaseindex.ChannelStable && s.Channel != releaseindex.ChannelNext || !line(s.ImagesProblem, 400) || s.HoldSeconds < 1 || s.HoldSeconds > 86400 || s.TrafficSteps < 1 || s.TrafficSteps > 11 ||
		s.Room.MemoryNeeded > 1<<60 || s.Room.MemoryFree > 1<<60 || s.Room.DiskNeeded > 1<<60 || s.Room.DiskFree > 1<<60) {
		return bad
	}
	if t := r.Task; t != nil {
		switch t.State {
		case TaskRunning, TaskSucceeded, TaskRolledBack, TaskFailed:
		default:
			return bad
		}
		if t.ID == "" || !line(t.ID, 128) || !line(t.Detail, 1000) || !line(t.SupportReference, 128) {
			return bad
		}
	}
	return nil
}

// line reports whether s is one line of at most limit bytes.
func line(s string, limit int) bool {
	return len(s) <= limit && utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

// Line is s without line breaks and at most limit bytes of whole characters.
func Line(s string, limit int) string {
	s = strings.Join(strings.FieldsFunc(s, unicode.IsControl), " ")
	if len(s) > limit {
		s = s[:limit]
	}
	return strings.ToValidUTF8(s, "")
}
