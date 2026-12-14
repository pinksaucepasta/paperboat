//go:build windows

package service

type WindowsExecutableIdentity struct {
	Executable, SHA256 string
	Length             int64
}
