// Package managedssh defines the managed SSH wire documents and public-key identity.
package managedssh

type TargetDocument struct {
	Type                  string `json:"type"`
	Version               int    `json:"version"`
	MachineID             string `json:"machine_id"`
	MachineGeneration     uint64 `json:"machine_generation"`
	OSUser                string `json:"os_user"`
	Port                  uint16 `json:"port"`
	ReconciliationVersion uint64 `json:"reconciliation_version"`
	CreatedAt             string `json:"created_at"`
	UpdatedAt             string `json:"updated_at"`
}

type HostKeySetDocument struct {
	Type                  string   `json:"type"`
	Version               int      `json:"version"`
	SetID                 string   `json:"set_id"`
	MachineID             string   `json:"machine_id"`
	MachineGeneration     uint64   `json:"machine_generation"`
	ObservationGeneration uint64   `json:"observation_generation"`
	Fingerprint           string   `json:"fingerprint"`
	Keys                  []string `json:"keys"`
	State                 string   `json:"state"`
	ReconciliationVersion uint64   `json:"reconciliation_version"`
	ObservedAt            string   `json:"observed_at"`
	PromotedAt            string   `json:"promoted_at,omitempty"`
}

// CertificateDocument is a short-lived user certificate for one machine: principal OSUser, usable until ValidBefore.
type CertificateDocument struct {
	Type              string `json:"type"`
	Version           int    `json:"version"`
	MachineID         string `json:"machine_id"`
	MachineGeneration uint64 `json:"machine_generation"`
	OSUser            string `json:"os_user"`
	Certificate       string `json:"certificate"`
	ValidBefore       string `json:"valid_before"`
}

// UserCAsDocument is a machine's managed-SSH CA set as a CASetClaims token (typ CASetType) signed by the server's
// mint key, at most MaxCASetTokenBytes. Hosts verify it against the JWKS before using any of it, so neither the
// network nor a local process can hand them a CA of its own or an emptied revocation list.
type UserCAsDocument struct {
	Signed string `json:"signed"`
}

// MaxCASetTokenBytes bounds a signed CA set wherever it is read (server response, the Windows service's admin op):
// about 30,000 revoked key IDs.
const MaxCASetTokenBytes = 4 << 20
