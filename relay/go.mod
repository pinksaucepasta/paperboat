module github.com/pinksaucepasta/paperboat/relay

go 1.27.5

require (
	github.com/coder/websocket v1.8.15
	github.com/getsentry/sentry-go v0.49.0
	github.com/pinksaucepasta/paperboat/shared v0.0.0
	github.com/quic-go/quic-go v0.61.0
	go4.org/mem v0.0.0-20240501181205-ae6ca9944745
	golang.org/x/sys v0.51.0
	tailscale.com v1.103.0-pre.0.20260923014604-610b05c58e8d
)

require (
	github.com/google/uuid v1.6.0 // indirect
	github.com/mholt/acmez/v3 v3.1.7 // indirect
	golang.org/x/crypto v0.61.0 // indirect
	golang.org/x/exp v0.0.0-20260908205506-85c1c2202aba // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	golang.org/x/time v0.16.0 // indirect
)

replace tailscale.com => github.com/pinksaucepasta/tailscale v1.103.0-pre.0.20261222091318-8b06f94c7d09

replace github.com/pinksaucepasta/paperboat/shared => ../shared

replace github.com/quic-go/quic-go => github.com/pinksaucepasta/quic-go v0.61.1-paperboat.1
