//go:build windows

package wfp

import (
	"errors"
	"net/netip"
	"runtime"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Connection is one open TCP connection over IPv6.
type Connection struct{ Local, Remote netip.AddrPort }

// endHold is how long End keeps its filters: an open connection is judged again at its next packet.
const endHold = 10 * time.Second

const sessionDynamic wtFwpmSessionFlagsValue = 1 // FWPM_SESSION_FLAG_DYNAMIC: what it added goes with it

// FWPM_LAYER_ALE_AUTH_CONNECT_V6 (4a72393b-319f-44bc-84c3-ba54dcb3b6b4), fwpmu.h
var layerConnectV6 = windows.GUID{Data1: 0x4a72393b, Data2: 0x319f, Data3: 0x44bc, Data4: [8]byte{0x84, 0xc3, 0xba, 0x54, 0xdc, 0xb3, 0xb6, 0xb4}}

// End blocks exactly these connections for endHold, in a filter session of its own that leaves nothing behind: Windows
// resets each at its next packet.
func End(connections []Connection) error {
	display, err := createWtFwpmDisplayData0("Paperboat exit node switch", "Ends connections a browser opened before the exit node was turned on")
	if err != nil {
		return err
	}
	session := wtFwpmSession0{displayData: *display, flags: sessionDynamic}
	var engine uintptr
	if err := fwpmEngineOpen0(nil, cRPC_C_AUTHN_WINNT, nil, &session, unsafe.Pointer(&engine)); err != nil {
		return err
	}
	defer fwpmEngineClose0(engine)
	sublayer, err := windows.GenerateGUID()
	if err != nil {
		return err
	}
	if err := fwpmSubLayerAdd0(engine, &wtFwpmSublayer0{subLayerKey: sublayer, displayData: *display, weight: 0xffff}, 0); err != nil {
		return err
	}
	var failed error
	for _, connection := range connections {
		remote := connection.Remote.Addr().As16()
		conditions := []wtFwpmFilterCondition0{protocol(), blobCondition(cFWPM_CONDITION_IP_REMOTE_ADDRESS, cFWP_BYTE_ARRAY16_TYPE, unsafe.Pointer(&remote)),
			uint16Condition(cFWPM_CONDITION_IP_REMOTE_PORT, connection.Remote.Port()), uint16Condition(cFWPM_CONDITION_IP_LOCAL_PORT, connection.Local.Port())}
		filter := wtFwpmFilter0{displayData: *display, layerKey: layerConnectV6, subLayerKey: sublayer, weight: filterWeight(15),
			numFilterConditions: uint32(len(conditions)), filterCondition: &conditions[0], action: wtFwpmAction0{_type: cFWP_ACTION_BLOCK}}
		var id uint64
		failed = errors.Join(failed, fwpmFilterAdd0(engine, &filter, 0, &id))
		runtime.KeepAlive(&remote)
	}
	time.Sleep(endHold)
	return failed
}
