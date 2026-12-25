package teaminbox

import "fmt"

// ManifestLimitError reports only public configured limits, never file metadata.
type ManifestLimitError struct {
	MaxBatchFiles int `json:"max_batch_files"`
}

func (*ManifestLimitError) Error() string {
	return "Reduce the number of files to the configured transfer limit."
}
func (*ManifestLimitError) Unwrap() error { return ErrInvalid }

// HeldTooLargeError is a send to an offline computer that is larger than what a machine keeps for one.
type HeldTooLargeError struct{ TotalBytes, MaxBytes int64 }

func (e *HeldTooLargeError) Error() string {
	return fmt.Sprintf("The destination machine is offline, and this transfer is %d bytes. A machine holds up to %d bytes for it. Send less, or retry when it is online.", e.TotalBytes, e.MaxBytes)
}

// MaximumTotalBytes is a sanity bound, far above any transfer mode's.
const MaximumTotalBytes int64 = 1 << 60
