package errorreport

var NewTestReporter = newSignalReporter

// resetGatewayReferences: the table is process-global, and a repeat under -count would find the kind already seen.
func resetGatewayReferences() {
	gatewayMu.Lock()
	defer gatewayMu.Unlock()
	clear(gatewayReferences)
}
