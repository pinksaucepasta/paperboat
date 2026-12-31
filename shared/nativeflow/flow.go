// Package nativeflow is the machine's network flow log: one row per native stream the host admitted or refused,
// posted to the control plane under the machine proof (the proof covers the body bytes, so field order is part of
// the contract). The server owns workspace and source attribution; nativeusage.Batch is separate and untouched.
package nativeflow

import "time"

const Path = "/v1/usage/native-flows" // POST, machine proof over the body (same as /v1/usage/native)
const MaxFlows = 256                  // per POST
const MaxTarget = 256
const MaxDropped = 1 << 20 // per batch: the server refuses a batch with more, so the host sends at most this

// Consumers only the flow log has: what a row is called, never a stream header's consumer.
const (
	// ExitNode is traffic sent through the machine as an exit node. Its rows never name a destination or a port.
	ExitNode = "exit_node"
	// Files is the console's channel to a machine's files and Inbox (peerconsumer.Machine).
	Files = "files"
)

type Flow struct {
	ID              string     `json:"id"`                          // host-generated, 32 lowercase hex (crypto/rand)
	Outcome         string     `json:"outcome"`                     // allowed | denied
	Reason          string     `json:"reason,omitempty"`            // denied only: header_invalid | deadline_passed | credential | scope | unavailable | login_not_allowed | revoked
	Consumer        string     `json:"consumer"`                    // peerconsumer name, ExitNode, Files or "unknown"
	Target          string     `json:"target,omitempty"`            // private: the machine's port, or a LAN target's host:port; ssh: login user; else empty. Only if it decoded as a valid binding/login.
	AccessSessionID string     `json:"access_session_id,omitempty"` // allowed online streams
	PeerAccountID   string     `json:"peer_account_id,omitempty"`
	PeerEndpointID  string     `json:"peer_endpoint_id,omitempty"`
	Mode            string     `json:"mode"` // direct | relay | edge (last observed)
	NodeID          string     `json:"node_id,omitempty"`
	StartedAt       time.Time  `json:"started_at"`
	LastSeen        time.Time  `json:"last_seen"`
	EndedAt         *time.Time `json:"ended_at,omitempty"`     // nil while open
	CloseReason     string     `json:"close_reason,omitempty"` // closed | revoked | host_restarted (with EndedAt)
	UploadBytes     int64      `json:"upload_bytes"`           // cumulative for this flow
	DownloadBytes   int64      `json:"download_bytes"`
	Count           int        `json:"count"` // >=1; >1 only for coalesced rows
	// Growing rows take in further connections of their kind: they are not final, even with EndedAt set (no
	// connection of theirs is open now).
	Growing bool `json:"growing,omitempty"`
}

type Batch struct {
	Flows   []Flow `json:"flows"`
	Dropped int64  `json:"dropped"` // flows not logged since the last accepted batch (host caps)
}

type Receipt struct {
	Rejected []int `json:"rejected"` // indices the server refused; the host drops them (and logs once)
}
