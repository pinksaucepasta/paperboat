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

// UserCAsDocument lists the user CA public keys a machine trusts for managed SSH (at most MaxUserCAs), the principal
// every certificate must carry (the CA lines' principals= option) and the key IDs of still-valid certificates it must
// refuse. Signed is the same set as a CASetClaims token (typ CASetType) signed by the server's mint key: the host
// service verifies it against the JWKS before it writes any of it, so a local process cannot hand it a CA of its own.
type UserCAsDocument struct {
	Type              string   `json:"type"`
	Version           int      `json:"version"`
	MachineID         string   `json:"machine_id"`
	MachineGeneration uint64   `json:"machine_generation"`
	Keys              []string `json:"keys"`
	Principal         string   `json:"principal"`
	RevokedKeyIDs     []string `json:"revoked_key_ids"`
	Signed            string   `json:"signed"`
}
