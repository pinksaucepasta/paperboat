// Package machinechannel names the console's end-to-end encrypted channel to one machine: what a browser reads from
// the machine itself, so neither the server nor an edge ever sees it. The server decides who may open it and signs
// what it may do; the machine checks that signature on every request.
package machinechannel

import "github.com/pinksaucepasta/paperboat/shared/terminaldetails"

const (
	// Role is the browser ticket role of the channel.
	Role = "machine"
	// CredentialClass is the machine credential the server mints when the edge admits the channel.
	CredentialClass = "browser_machine_operation"
	// Capability is the frame capability of every request on the channel.
	Capability = "machine.v1"

	// ScopeOpen opens the channel. ScopeInbox adds the machine's Inbox: list, read, delete and send on.
	ScopeOpen  = "machine:open"
	ScopeInbox = "inbox:manage"
)

// Request actions. An Inbox read answers InboxRange and then streams exactly Length bytes from Offset, ended by the
// event EventInboxRangeEnd.
const (
	ActionInboxList   = "inbox-list"
	ActionInboxRead   = "inbox-read"
	ActionInboxDelete = "inbox-delete"
	// ActionInboxSend has the machine itself send the file or folder to MachineID, as pb send there does, and answers InboxSend. The
	// first request with a SendID starts the send; the same request again says how far it is.
	ActionInboxSend = "inbox-send"

	EventInboxRangeEnd = "inbox_range_end"
)

// MaxInboxRange bounds one Inbox read, so a browser asks for the next range only as fast as it stores them.
const MaxInboxRange = 1 << 20

// Refusals of an Inbox request; the others are the protocol's own.
const (
	ErrorInboxFileNotFound = "inbox_file_not_found"
	ErrorInboxFileChanged  = "inbox_file_changed" // the file is no longer the one Etag names
	ErrorInboxUnavailable  = "inbox_unavailable"
)

// Request is the payload of a Capability request.
type Request struct {
	Action string `json:"action"`
	FileID string `json:"file_id,omitempty"`
	Offset int64  `json:"offset,omitempty"`
	Length int64  `json:"length,omitempty"`
	// Path goes inside the delivered folder FileID names, slash-separated: ActionInboxList lists that one folder level, and
	// ActionInboxRead reads that file. A read of the folder itself, without a Path, reads a tar of it.
	Path string `json:"path,omitempty"`
	// Etag names the file's content as an earlier InboxRange did; a read continues only that content.
	Etag string `json:"etag,omitempty"`
	// SendID, MachineID (the destination) and HolderID (which machine keeps the file while that is offline, "" for the
	// one asked) are ActionInboxSend's. Remove deletes the file from the Inbox once it was sent.
	SendID    string `json:"send_id,omitempty"`
	MachineID string `json:"machine_id,omitempty"`
	HolderID  string `json:"holder_id,omitempty"`
	Remove    bool   `json:"remove,omitempty"`
	// Poll asks how far the send SendID names is and never starts it.
	Poll bool `json:"poll,omitempty"`
	// SessionIDs or Lists, and Grant, ask what shared/terminaldetails answers (Action); any open channel may.
	SessionIDs []string                     `json:"session_ids,omitempty"`
	Lists      []terminaldetails.SealedList `json:"lists,omitempty"`
	Grant      string                       `json:"grant,omitempty"`
}

// InboxRange answers ActionInboxRead.
type InboxRange struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	Etag   string `json:"etag"`
	Offset int64  `json:"offset"`
	Length int64  `json:"length"`
}

// The states of an InboxSend.
const (
	InboxSendStarting = "starting" // whether the machine can send for the asker is not known yet
	InboxSendSending  = "sending"
	InboxSendSent     = "sent"
	InboxSendFailed   = "failed"
	// InboxSendNotSignedIn: the machine is signed in as somebody else or not at all, so it sent nothing and will not. The
	// asker's browser may carry the file with the asker's own rights; Etag and SHA256 name the content.
	InboxSendNotSignedIn = "not_signed_in"
)

// InboxSend answers ActionInboxSend.
type InboxSend struct {
	State string `json:"state"`
	Sent  int64  `json:"sent"`
	Size  int64  `json:"size"`
	Error string `json:"error,omitempty"` // pb send's error code
	// Etag and SHA256 (hex) come with InboxSendNotSignedIn for a file; without them it is a folder, which no browser carries.
	Etag   string `json:"etag,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
}

// Scopes are the credential scopes of a channel.
func Scopes(inbox bool) []string {
	if inbox {
		return []string{ScopeOpen, ScopeInbox}
	}
	return []string{ScopeOpen}
}
