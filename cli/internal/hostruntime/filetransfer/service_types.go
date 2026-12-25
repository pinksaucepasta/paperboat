package filetransfer

import (
	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"
	"io"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store"
)

const (
	MaxBatchFiles = 10_000 // sanity bound on one manifest; sizes are the real limit
	Retention     = 7 * 24 * time.Hour

	// cancellationDrainTimeout bounds a DELETE while an HTTP upload is
	// unwinding. We must not remove a partial file until its active writer has
	// closed it: Windows rejects removal of an open file.
	cancellationDrainTimeout = 5 * time.Second
)

type Policy struct {
	Revision               string `json:"revision"`
	MaxBatchFiles          int    `json:"max_batch_files"`
	MaxConcurrentTransfers int    `json:"max_concurrent_transfers"`
	RetentionSeconds       int64  `json:"retention_seconds"`
	DeliveryTimeoutSeconds int64  `json:"delivery_timeout_seconds"`
	MaxPendingSpoolBytes   int64  `json:"max_pending_spool_bytes"`
	AutomaticMaxBatchBytes int64  `json:"automatic_max_batch_bytes,omitempty"`
}

// AutomaticTransferLimit is the largest Automatic transfer: 2,000,000,000 bytes (PLAN 3b, File transfer modes).
const AutomaticTransferLimit = terminalprotocol.AutomaticTransferLimit

// Bounds is the per-file and per-batch byte bound: the Automatic batch bound for both (an Unlimited batch carries
// its own signed claim and replaces it, see CreateRequest).
func (p Policy) Bounds() (file, batch int64) {
	return p.AutomaticMaxBatchBytes, p.AutomaticMaxBatchBytes
}

func (p Policy) ValidBounds() bool {
	file, batch := p.Bounds()
	return file > 0 && file <= batch && batch <= AutomaticTransferLimit && p.MaxPendingSpoolBytes >= batch
}

// DefaultPolicy is in force until the server's policy arrives: the Automatic bound, never unbounded.
var DefaultPolicy = Policy{Revision: "file-transfer-v1", AutomaticMaxBatchBytes: AutomaticTransferLimit, MaxBatchFiles: MaxBatchFiles, MaxConcurrentTransfers: 2, RetentionSeconds: int64(Retention / time.Second), DeliveryTimeoutSeconds: 600, MaxPendingSpoolBytes: AutomaticTransferLimit}

const (
	// heldBatches times MaxPendingSpoolBytes (one device's bound) is what this machine holds for all other devices
	// together. An unlimited batch is bounded by heldReserveBytes alone, but counts for the next automatic one.
	heldBatches = 5
	// heldReserveBytes stays free on the disk whatever is held: files that wait for days must never fill it.
	heldReserveBytes = 1 << 30
)

type PolicyStore struct {
	mu     sync.RWMutex
	policy Policy
}

func NewPolicyStore(policy Policy) *PolicyStore {
	if !policy.Valid() {
		policy = DefaultPolicy
	}
	return &PolicyStore{policy: policy}
}

func (s *PolicyStore) Current() Policy { s.mu.RLock(); defer s.mu.RUnlock(); return s.policy }

func (s *PolicyStore) Update(policy Policy) error {
	if !policy.Valid() {
		return &Error{Code: InvalidSize}
	}
	s.mu.Lock()
	s.policy = policy
	s.mu.Unlock()
	return nil
}

func (p Policy) Valid() bool {
	return p.Revision != "" && p.ValidBounds() && p.MaxBatchFiles > 0 && p.MaxBatchFiles <= MaxBatchFiles && p.MaxConcurrentTransfers > 0 && p.MaxConcurrentTransfers <= 2 && p.RetentionSeconds > 0 && p.DeliveryTimeoutSeconds > 0
}

type File struct {
	Basename string `json:"basename"`
	Size     int64  `json:"size"`
	SHA256   string `json:"sha256"`
	// Directory says the bytes are the tar of a folder, which the receiver unpacks into a folder named Basename.
	Directory bool `json:"directory,omitempty"`
}

// Waiting is a transfer its collector has yet to fetch, as the collector's manifest reads it.
type Waiting struct {
	store.FileTransfer
	// Directory says the bytes are the tar of a folder, which the collector unpacks.
	Directory bool `json:"directory,omitempty"`
}

type CreateRequest struct {
	BatchID              string
	SourceMachineID      string
	DestinationMachineID string
	InitiatingUserID     string
	SessionID            string
	DeliveryClientID     string
	Files                []File
	// MaxBytes and TransferMode are the credential's signed transfer claims (PLAN 3b File transfer modes). When the
	// credential carries them they replace the policy caps as this batch's bound: automatic is bounded by MaxBytes
	// (its declared total), unlimited by nothing but the destination's free space.
	MaxBytes     int64
	TransferMode string
}

type Config struct {
	Root        string
	PublishRoot func() (string, error)
	// EnsurePublishRoot creates and checks a directory files are published into (the Inbox, or a receipt's
	// directory): the runtime passes inbox.EnsurePath, which on Windows also applies and checks the protected
	// owner-only DACL. Default: an owner-only (0700) directory.
	EnsurePublishRoot func(string) error
	LocalMachineID    string
	// Platform is the OS of this machine ("windows", "darwin", "linux"): the names it can store. Default: runtime.GOOS.
	Platform                 string
	Store                    *store.Store
	Now                      func() time.Time
	Random                   io.Reader
	Policy                   *PolicyStore
	CancellationDrainTimeout time.Duration
	// FreeSpace reports the bytes available on the disk holding a path; zero uses the real disk.
	FreeSpace func(string) (uint64, error)
	// MaxFile reports the largest single file the disk holding a path can store and the file system's name; zero uses the real disk.
	MaxFile func(string) (uint64, string, error)
}

type Service struct {
	heldArrived chan struct{} // a batch kept for a device to collect is complete (HeldArrived)
	config      Config
	heldMu      sync.Mutex // held from requireHeldRoom until the batch it admitted is recorded
	slotMu      sync.Mutex
	active      int
	locks       sync.Map
	cancels     sync.Map
	writes      sync.Map
}

type transferCancellation struct {
	once sync.Once
	done chan struct{}
}

type transferWrite struct{ done chan struct{} }
