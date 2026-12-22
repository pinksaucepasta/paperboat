package machineguard

// Only a Linux container has a guard without root; refuse if that ever changes.
func socketHeldHere(uint32) bool { return false }

func udpSocketsOn(uint16) ([]socketOwner, error) { return nil, errAttributionUnsupported }
