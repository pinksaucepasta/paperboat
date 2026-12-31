package main

import (
	"slices"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/envinject"
)

// launchWarning is the typed form of a launch notice in JSON output.
type launchWarning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

const (
	environmentPendingMessage       = "Paperboat ENV not applied: ENV needs Paperboat online or an unlocked vault; delivery to this machine is pending. The command ran without your managed values; unlock your variables in the console or with `pb env unlock` on any of your machines, or run it again once `pb status` shows Paperboat is reachable."
	environmentOfflineMessage       = "Paperboat ENV not applied: ENV needs Paperboat online. The command ran without your managed values; run it again once `pb status` shows Paperboat is reachable."
	environmentHeldMessage          = "Paperboat did not answer; using the last known ENV."
	environmentUndeliverableMessage = "Paperboat ENV not applied: delivery to this machine failed. The command ran without your managed values; run `pb env host show` to see its delivery state."
)

// launchWarnings are the notices of a launch that ran without its managed ENV; one that ran with the last known ENV is
// told to a person only (launchWarningLine).
func launchWarnings(codes []string) []launchWarning {
	var out []launchWarning
	for _, code := range codes {
		switch code {
		case envinject.LaunchNoticePending:
			out = append(out, launchWarning{Code: code, Message: environmentPendingMessage})
		case envinject.LaunchNoticeOffline:
			out = append(out, launchWarning{Code: code, Message: environmentOfflineMessage})
		case envinject.LaunchNoticeUndeliverable:
			out = append(out, launchWarning{Code: code, Message: environmentUndeliverableMessage})
		}
	}
	return out
}

// launchWarningLine is the one stderr line shown for a launch's notices.
func launchWarningLine(codes []string) string {
	for _, warning := range launchWarnings(codes) {
		return warning.Message
	}
	if slices.Contains(codes, envinject.LaunchNoticeHeld) {
		return environmentHeldMessage
	}
	return ""
}
