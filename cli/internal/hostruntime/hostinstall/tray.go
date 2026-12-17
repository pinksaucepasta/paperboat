package hostinstall

import (
	"bytes"
	"encoding/binary"
	"unicode/utf16"

	"github.com/pinksaucepasta/paperboat/cli/internal/traybin"
)

// trayPayload is the menu bar app this pb carries (internal/traybin); tests replace it.
var trayPayload = func() []byte { return traybin.Binary }

// trayShortcut is a Windows shell link (MS-SHLLINK) to target: the header and a LinkInfo with the target's local
// path, plus its Unicode path as the relative path and working directory, which is all Explorer and the Start menu
// need to start it and show its icon.
func trayShortcut(target string) []byte {
	const (
		hasLinkInfo     = 0x00000002
		hasRelativePath = 0x00000008
		hasWorkingDir   = 0x00000010
		isUnicode       = 0x00000080
		fileNormal      = 0x00000080
		showNormal      = 1
	)
	var out bytes.Buffer
	le := func(v any) { _ = binary.Write(&out, binary.LittleEndian, v) }
	le(uint32(0x4C))
	out.Write([]byte{0x01, 0x14, 0x02, 0x00, 0x00, 0x00, 0x00, 0x00, 0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}) // CLSID_ShellLink
	le(uint32(hasLinkInfo | hasRelativePath | hasWorkingDir | isUnicode))
	le(uint32(fileNormal))
	le([3]uint64{})        // creation, access, write times
	le(uint32(0))          // file size
	le(int32(0))           // icon index
	le(uint32(showNormal)) // show command
	le(uint16(0))          // hot key
	le([10]byte{})         // reserved

	// LinkInfo: header, VolumeID (fixed drive, no label), local base path (ANSI), common path suffix.
	volume := []byte{}
	volume = binary.LittleEndian.AppendUint32(volume, 0x11) // VolumeIDSize
	volume = binary.LittleEndian.AppendUint32(volume, 3)    // DRIVE_FIXED
	volume = binary.LittleEndian.AppendUint32(volume, 0)    // serial
	volume = binary.LittleEndian.AppendUint32(volume, 0x10) // label offset
	volume = append(volume, 0)                              // empty label
	base := append([]byte(target), 0)
	const header = 0x1C
	info := []byte{}
	size := header + len(volume) + len(base) + 1
	info = binary.LittleEndian.AppendUint32(info, uint32(size))
	info = binary.LittleEndian.AppendUint32(info, header)
	info = binary.LittleEndian.AppendUint32(info, 1) // VolumeIDAndLocalBasePath
	info = binary.LittleEndian.AppendUint32(info, header)
	info = binary.LittleEndian.AppendUint32(info, uint32(header+len(volume)))
	info = binary.LittleEndian.AppendUint32(info, 0) // no network path
	info = binary.LittleEndian.AppendUint32(info, uint32(header+len(volume)+len(base)))
	info = append(info, volume...)
	info = append(info, base...)
	info = append(info, 0)
	out.Write(info)

	for _, text := range []string{target, dirOf(target)} {
		units := utf16.Encode([]rune(text))
		le(uint16(len(units)))
		le(units)
	}
	le(uint32(0)) // terminal block
	return out.Bytes()
}

// dirOf is target's folder in Windows syntax (the shortcut is built on every platform in tests).
func dirOf(target string) string {
	for i := len(target) - 1; i >= 0; i-- {
		if target[i] == '\\' {
			return target[:i]
		}
	}
	return target
}
