//go:build darwin

package machineguard

import (
	"bytes"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The PF requests below are XNU's bsd/net/pfvar.h, which the SDK does not ship. A request's number holds its structure's
// size, so a macOS that changes one refuses the request (ENOTTY) and the guard checks the whole policy with pfctl.
type (
	pfRulesRequest struct {
		_, ticket, _, count uint32
		anchor, _           [1024]byte
		_                   [1004]byte
		action              uint8 // struct pf_rule's, which kind of rules to report
		_                   [35]byte
	}
	pfAnchorsRequest struct {
		nr   uint32
		path [1024]byte
		name [64]byte
	}
	pfStatusRequest struct {
		_       [47]uint64
		running uint32
		_       [3]uint32
		since   uint64
		_       [40]byte
	}
	pfInterface struct {
		name  [16]byte
		_     [17]uint64
		flags int32
		_     [3]int32
	}
	pfInterfacesRequest struct {
		name                   [16]byte
		buffer                 *pfInterface
		entrySize, count, _, _ int32
	}
)

const (
	pfInterfaceSkip = 0x100
	pfAnchorLimit   = 64 // darwinValidatePolicy's bound on the anchors it inspects
)

func pfRequest[T any](fd int, number uintptr, request *T) error {
	command := 0xC0000000 | unsafe.Sizeof(*request)<<16 | 'D'<<8 | number // _IOWR('D', number, T)
	//lint:ignore SA1019 x/sys has no wrapper for PF's requests; only the SYS_ constants are deprecated
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), command, uintptr(unsafe.Pointer(request))); errno != 0 {
		return errno
	}
	return nil
}

// pfGeneration is what moves when any program changes what protectionIntact reads from PF: whether PF runs and since when,
// whether it skips lo0, and for every anchor the ticket and the number of its rules of each kind (the kernel gives a rule
// list a new ticket on every load, flush, insert and delete). About 40 ioctls, where the check itself starts 9 or more
// pfctl processes. A var for the tests, which have no PF.
var pfGeneration = func() (string, error) {
	fd, err := unix.Open("/dev/pf", unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", err
	}
	defer unix.Close(fd)
	var status pfStatusRequest
	if err := pfRequest(fd, 21, &status); err != nil { // DIOCGETSTATUS
		return "", err
	}
	lo0 := new(pfInterface)
	interfaces := pfInterfacesRequest{buffer: lo0, entrySize: int32(unsafe.Sizeof(*lo0)), count: 1}
	copy(interfaces.name[:], "lo0")
	err = pfRequest(fd, 87, &interfaces) // DIOCIGETIFACES
	runtime.KeepAlive(lo0)
	if err != nil {
		return "", err
	}
	if pfText(lo0.name[:]) != "lo0" {
		return "", errors.New("PF did not report lo0")
	}
	var out strings.Builder
	fmt.Fprintf(&out, "running %d since %d skip %d\n", status.running, status.since, lo0.flags&pfInterfaceSkip)
	anchors := []string{""} // the root ruleset, then every anchor below it
	for i := 0; i < len(anchors); i++ {
		if len(anchors) > pfAnchorLimit {
			return "", errors.New("PF has too many anchors")
		}
		path := anchors[i]
		fmt.Fprintf(&out, "%q", path)
		for _, action := range []uint8{0, 2, 4, 8} { // PF_PASS, PF_SCRUB, PF_NAT, PF_RDR: the filter, scrub, nat and rdr rules
			rules := pfRulesRequest{action: action}
			copy(rules.anchor[:], path)
			if err := pfRequest(fd, 6, &rules); err != nil { // DIOCGETRULES
				return "", err
			}
			fmt.Fprintf(&out, " %d/%d", rules.ticket, rules.count)
		}
		out.WriteByte('\n')
		var children pfAnchorsRequest
		copy(children.path[:], path)
		if err := pfRequest(fd, 58, &children); err != nil { // DIOCGETRULESETS
			return "", err
		}
		for nr := range min(children.nr, pfAnchorLimit) {
			child := pfAnchorsRequest{nr: nr, path: children.path}
			if err := pfRequest(fd, 59, &child); err != nil { // DIOCGETRULESET
				return "", err
			}
			anchors = append(anchors, strings.TrimPrefix(path+"/"+pfText(child.name[:]), "/"))
		}
	}
	return out.String(), nil
}

func pfText(field []byte) string {
	text, _, _ := bytes.Cut(field, []byte{0})
	return string(text)
}
