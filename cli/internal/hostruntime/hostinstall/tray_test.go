package hostinstall

import (
	"bytes"
	"encoding/binary"
	"testing"
	"unicode/utf16"
)

// parsedShortcut is what a Windows shell link says, read back the way Explorer reads it (MS-SHLLINK 2.1 to 2.4).
type parsedShortcut struct {
	flags, attributes, showCommand uint32
	clsid                          []byte
	localBasePath, suffix          string
	relativePath, workingDir       string
	trailing                       []byte
}

func parseShortcut(t *testing.T, data []byte) parsedShortcut {
	t.Helper()
	le := binary.LittleEndian
	if len(data) < 0x4C+4 || le.Uint32(data) != 0x4C {
		t.Fatalf("header size field is not 0x4C: % x", data[:min(len(data), 8)])
	}
	p := parsedShortcut{
		clsid:       data[4:20],
		flags:       le.Uint32(data[20:]),
		attributes:  le.Uint32(data[24:]),
		showCommand: le.Uint32(data[0x3C:]),
	}
	rest := data[0x4C:]
	// LinkInfo (flag 0x2): the local base path is a NUL-terminated ANSI string at its own offset, then the suffix.
	size := le.Uint32(rest)
	if p.flags&0x2 == 0 || int(size) > len(rest) {
		t.Fatalf("no LinkInfo or its size %d overruns %d bytes", size, len(rest))
	}
	info := rest[:size]
	headerSize, infoFlags := le.Uint32(info[4:]), le.Uint32(info[8:])
	volumeOffset, baseOffset, networkOffset, suffixOffset := le.Uint32(info[12:]), le.Uint32(info[16:]), le.Uint32(info[20:]), le.Uint32(info[24:])
	if headerSize != 0x1C || infoFlags != 1 || volumeOffset != headerSize || networkOffset != 0 {
		t.Fatalf("LinkInfo header: size %#x flags %#x volume %#x network %#x", headerSize, infoFlags, volumeOffset, networkOffset)
	}
	if volumeSize := le.Uint32(info[volumeOffset:]); volumeOffset+volumeSize != baseOffset || le.Uint32(info[volumeOffset+4:]) != 3 {
		t.Fatalf("VolumeID size %d (base at %d) or drive type %d: want a fixed drive ending where the base path starts", volumeSize, baseOffset, le.Uint32(info[volumeOffset+4:]))
	}
	p.localBasePath = cString(t, info[baseOffset:])
	p.suffix = cString(t, info[suffixOffset:])
	if int(suffixOffset) != int(baseOffset)+len(p.localBasePath)+1 || int(size) != int(suffixOffset)+len(p.suffix)+1 {
		t.Fatalf("LinkInfo offsets: base %d suffix %d size %d for base path %q", baseOffset, suffixOffset, size, p.localBasePath)
	}
	// StringData in flag order: relative path (0x8), working directory (0x10), each a count and UTF-16 units.
	rest = rest[size:]
	read := func(flag uint32) string {
		if p.flags&flag == 0 {
			t.Fatalf("flags %#x lack %#x", p.flags, flag)
		}
		if len(rest) < 2 {
			t.Fatalf("string data cut short for %#x", flag)
		}
		n := int(le.Uint16(rest))
		if len(rest) < 2+2*n {
			t.Fatalf("string data for %#x claims %d units, %d bytes left", flag, n, len(rest)-2)
		}
		units := make([]uint16, n)
		for i := range units {
			units[i] = le.Uint16(rest[2+2*i:])
		}
		rest = rest[2+2*n:]
		return string(utf16.Decode(units))
	}
	p.relativePath, p.workingDir = read(0x8), read(0x10)
	p.trailing = rest
	return p
}

func cString(t *testing.T, data []byte) string {
	t.Helper()
	end := bytes.IndexByte(data, 0)
	if end < 0 {
		t.Fatal("unterminated string in the link")
	}
	return string(data[:end])
}

func TestTrayShortcutIsAWellFormedShellLinkToTheTarget(t *testing.T) {
	const target = `C:\Program Files\Paperboat\bin\Paperboat.exe`
	data := trayShortcut(target)
	p := parseShortcut(t, data)
	if want := []byte{0x01, 0x14, 0x02, 0x00, 0x00, 0x00, 0x00, 0x00, 0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}; !bytes.Equal(p.clsid, want) { // 00021401-0000-0000-C000-000000000046
		t.Fatalf("LinkCLSID % x, want % x", p.clsid, want)
	}
	if want := uint32(0x2 | 0x8 | 0x10 | 0x80); p.flags != want { // HasLinkInfo, HasRelativePath, HasWorkingDir, IsUnicode
		t.Fatalf("LinkFlags %#x, want %#x", p.flags, want)
	}
	if p.attributes != 0x80 || p.showCommand != 1 {
		t.Fatalf("attributes %#x show command %d, want FILE_ATTRIBUTE_NORMAL and SW_SHOWNORMAL", p.attributes, p.showCommand)
	}
	if p.localBasePath != target || p.suffix != "" {
		t.Fatalf("local base path %q suffix %q, want %q and none", p.localBasePath, p.suffix, target)
	}
	if p.relativePath != target {
		t.Fatalf("relative path %q, want the target %q", p.relativePath, target)
	}
	if p.workingDir != `C:\Program Files\Paperboat\bin` {
		t.Fatalf("working directory %q", p.workingDir)
	}
	if !bytes.Equal(p.trailing, []byte{0, 0, 0, 0}) {
		t.Fatalf("a link ends with the 4-byte terminal block, got % x", p.trailing)
	}
}

func TestTrayShortcutKeepsANonASCIIPathInItsUnicodeStrings(t *testing.T) {
	const target = `D:\Programme\Päperboat 🚤\Paperboat.exe`
	p := parseShortcut(t, trayShortcut(target))
	if p.relativePath != target || p.workingDir != `D:\Programme\Päperboat 🚤` {
		t.Fatalf("relative path %q working directory %q", p.relativePath, p.workingDir)
	}
}

// EnsureTray on Windows rewrites the link only when it differs: the bytes must depend on nothing but the target.
func TestTrayShortcutIsDeterministicAndTargetSpecific(t *testing.T) {
	a, again, other := trayShortcut(`C:\a\Paperboat.exe`), trayShortcut(`C:\a\Paperboat.exe`), trayShortcut(`C:\b\Paperboat.exe`)
	if !bytes.Equal(a, again) {
		t.Fatal("two links to the same target differ, so every start would rewrite the Start menu entry")
	}
	if bytes.Equal(a, other) {
		t.Fatal("links to different targets are equal")
	}
}
