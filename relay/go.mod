module github.com/pinksaucepasta/paperboat/relay

go 1.27.5

require (
	github.com/getsentry/sentry-go v0.49.0
	github.com/pinksaucepasta/paperboat/shared v0.0.0
	tailscale.com v1.103.0-pre.0.20260923014604-610b05c58e8d
)

require (
	github.com/coder/websocket v1.8.15 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/quic-go/quic-go v0.61.0 // indirect
	go4.org/mem v0.0.0-20240501181205-ae6ca9944745 // indirect
	golang.org/x/crypto v0.61.0 // indirect
	golang.org/x/exp v0.0.0-20260908205506-85c1c2202aba // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	golang.org/x/time v0.16.0 // indirect
)

replace tailscale.com => github.com/paperboat-oss/tailscale v1.103.0-pre.0.20270101204740-e87c482c0cff

replace github.com/pinksaucepasta/paperboat/shared => ../shared

replace github.com/quic-go/quic-go => github.com/paperboat-oss/quic-go v0.67.0-paperboat.1
