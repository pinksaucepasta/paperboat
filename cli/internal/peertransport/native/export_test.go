package native

// SetPeerCloseSeen makes every peer-close watcher call seen after its connection ends and before it reads the close
// cause, so a test can order a local Close into that gap. Call it before the first Dial.
func (o *Owner) SetPeerCloseSeen(seen func()) { o.peerCloseSeen = seen }
