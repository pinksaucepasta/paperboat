package peerquic

import "github.com/pinksaucepasta/paperboat/shared/reporting"

// ResetRouterFailureLimit gives a test its own rate limit, so a repeated run is not held back by the one before.
func ResetRouterFailureLimit() { routerFailures = reporting.NewStreamFailureLog() }
