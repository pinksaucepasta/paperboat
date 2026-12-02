package machineguard

import "io"

// TrustWaitStep shows a live step on w while an OS trust dialog waits and returns the function that ends it.
// hostruntimecmd sets it to its StartWaitStep (the installer's spinner/elapsed helper; it imports this package,
// so it cannot be called directly). Nil leaves the wait without progress output.
var TrustWaitStep func(w io.Writer, text string) func(ok bool)

func startTrustWaitStep(w io.Writer, text string) func(ok bool) {
	if TrustWaitStep == nil {
		return func(bool) {}
	}
	return TrustWaitStep(w, text)
}
