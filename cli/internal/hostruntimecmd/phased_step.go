package hostruntimecmd

// stepPhase is one labeled part of a long wait: it shows until done reports true (nil for the last phase, which lasts
// until the work ends).
type stepPhase struct {
	text string
	done func() bool
}
