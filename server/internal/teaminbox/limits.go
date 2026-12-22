package teaminbox

// ManifestLimitError reports only public configured limits, never file metadata.
type ManifestLimitError struct {
	MaxBatchFiles int `json:"max_batch_files"`
}

func (*ManifestLimitError) Error() string {
	return "Reduce the number of files to the configured transfer limit."
}
func (*ManifestLimitError) Unwrap() error { return ErrInvalid }

// MaximumTotalBytes is a sanity bound, far above any transfer mode's.
const MaximumTotalBytes int64 = 1 << 60
