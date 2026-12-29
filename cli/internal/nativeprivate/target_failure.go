package nativeprivate

// TargetFailure is the reply byte of a private TCP stream that says why the publishing machine could not connect to the
// target, so a client can show the cause. It follows the refusal codes (0 is connected, 1-4 are access refusals):
// access was allowed here, so these are not flow-log denials.
type TargetFailure byte

const (
	TargetRefused     TargetFailure = 5  // connection refused: nothing listens on the port
	TargetTimeout     TargetFailure = 6  // no answer within the dial bound
	TargetUnreachable TargetFailure = 7  // no route, host down, or the name did not resolve on that machine
	TargetBlocked     TargetFailure = 8  // the machine's safety check refused the address
	TargetDenied      TargetFailure = 9  // the name leads to an address a deny rule closes
	TargetMoved       TargetFailure = 10 // the published device has another address now; ask for it
	TargetElsewhere   TargetFailure = 11 // the machine is not in the network this was published from
	TargetTwoNetworks TargetFailure = 12 // the machine is in two networks with the same addresses at once
)

func (f TargetFailure) Error() string {
	switch f {
	case TargetRefused:
		return "nothing is listening on the port"
	case TargetTimeout:
		return "the host did not answer in time"
	case TargetUnreachable:
		return "the machine cannot reach the host"
	case TargetBlocked:
		return "the machine does not connect to this address"
	case TargetDenied:
		return "an access rule blocks this host"
	case TargetMoved:
		return "the device has another address now"
	case TargetElsewhere:
		return "the machine is not in the network this was published from"
	case TargetTwoNetworks:
		return "the machine is connected to two networks with the same addresses"
	}
	return "the target could not be reached"
}

// TargetFailureOf reads a reply byte; false when it is not a target failure.
func TargetFailureOf(reply byte) (TargetFailure, bool) {
	f := TargetFailure(reply)
	return f, f >= TargetRefused && f <= TargetTwoNetworks
}
