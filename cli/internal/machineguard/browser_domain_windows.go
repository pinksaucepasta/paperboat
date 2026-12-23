//go:build windows

package machineguard

import "golang.org/x/sys/windows"

func validBrowserDomainOwner(owner string) bool {
	sid, err := windows.StringToSid(owner)
	return err == nil && sid.String() == owner
}
