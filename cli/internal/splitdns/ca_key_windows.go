//go:build windows

package splitdns

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	cryptProtectUIForbidden  = 1
	cryptProtectLocalMachine = 4
)

// sealCAKey ties the key at rest to this computer, so a backup or copied disk folder does not carry a usable one.
func sealCAKey(key []byte) ([]byte, error) {
	in, out := dataBlob(key), windows.DataBlob{}
	if err := windows.CryptProtectData(in, nil, nil, 0, nil, cryptProtectUIForbidden|cryptProtectLocalMachine, &out); err != nil {
		return nil, err
	}
	return takeBlob(out), nil
}

func openCAKey(sealed []byte) ([]byte, error) {
	in, out := dataBlob(sealed), windows.DataBlob{}
	if err := windows.CryptUnprotectData(in, nil, nil, 0, nil, cryptProtectUIForbidden, &out); err != nil {
		return nil, err
	}
	return takeBlob(out), nil
}

func dataBlob(data []byte) *windows.DataBlob {
	if len(data) == 0 {
		return &windows.DataBlob{}
	}
	return &windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
}

func takeBlob(blob windows.DataBlob) []byte {
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(blob.Data)))
	return append([]byte(nil), unsafe.Slice(blob.Data, blob.Size)...)
}
