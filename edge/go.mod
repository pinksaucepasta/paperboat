module github.com/pinksaucepasta/paperboat/edge

go 1.27.5

require (
	github.com/libp2p/go-buffer-pool v0.0.2 // indirect
	github.com/mholt/acmez/v3 v3.1.7 // indirect
	github.com/quic-go/qpack v0.6.0 // indirect
	golang.org/x/crypto v0.60.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
	golang.org/x/text v0.44.0 // indirect
)

require (
	github.com/coder/websocket v1.8.15
	github.com/getsentry/sentry-go v0.49.0
	github.com/google/uuid v1.6.0
	github.com/libp2p/go-yamux/v5 v5.1.0
	github.com/pinksaucepasta/paperboat/relay v0.0.0
	github.com/pinksaucepasta/paperboat/shared v0.0.0
	github.com/quic-go/quic-go v0.61.0
	github.com/realclientip/realclientip-go v1.0.0
	golang.org/x/net v0.64.0
	golang.org/x/time v0.16.0
)

replace github.com/pinksaucepasta/paperboat/shared => ../shared

replace github.com/pinksaucepasta/paperboat/relay => ../relay

replace github.com/quic-go/quic-go => github.com/pinksaucepasta/quic-go v0.61.1-paperboat.1
