//go:build windows

package windowsopenssh

import (
	"golang.org/x/sys/windows/svc/mgr"
)

// ServiceSnapshot records only an exactly owned managed SSH registration.
// The caller persists it in the protected native installation transaction.
type ServiceSnapshot struct {
	Present         bool                 `json:"present"`
	Configuration   mgr.Config           `json:"configuration"`
	Running         bool                 `json:"running"`
	Recovery        []mgr.RecoveryAction `json:"recovery"`
	RecoveryReset   uint32               `json:"recovery_reset"`
	RecoveryOnCrash bool                 `json:"recovery_on_crash"`
}
