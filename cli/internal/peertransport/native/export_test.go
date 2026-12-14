package native

// SetPeerCloseSeen makes every peer-close watcher call seen after its connection ends and before it reads the close
// cause, and the func seen returns once the watcher has marked (or not), so a test can order a local Close into that
// gap and wait for the outcome. Call it before the first Dial.
func (o *Owner) SetPeerCloseSeen(seen func() (done func())) { o.peerCloseSeen = seen }
