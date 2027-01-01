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

// endHold is how long End keeps its filters. An open connection is judged again at its next packet: a browser keeps a quiet
// one alive every 45 s, and gives up an HTTP/3 one after 30 s without an answer.
const endHold = time.Minute

const sessionDynamic wtFwpmSessionFlagsValue = 1 // FWPM_SESSION_FLAG_DYNAMIC: what it added goes with it, also after a crash

// FWPM_LAYER_ALE_AUTH_CONNECT_V6 (4a72393b-319f-44bc-84c3-ba54dcb3b6b4), fwpmu.h
var layerConnectV6 = windows.GUID{Data1: 0x4a72393b, Data2: 0x319f, Data3: 0x44bc, Data4: [8]byte{0x84, 0xc3, 0xba, 0x54, 0xdc, 0xb3, 0xb6, 0xb4}}

// End blocks exactly these connections, and the HTTP/3 (UDP port 443) of the program at path as far as it runs as user, for
// endHold, in a filter session of its own that leaves nothing behind.
func End(path, user string, connections []Connection) error {
	display, err := createWtFwpmDisplayData0("Paperboat exit node switch", "Ends connections a browser opened before the exit node was turned on")
	if err != nil {
		return err
	}
	app, err := appIDOf(path)
	if err != nil {
		return err
	}
	defer fwpmFreeMemory0(unsafe.Pointer(&app))
	sid, err := windows.StringToSid(user)
	if err != nil {
		return err
	}
	descriptor, err := sidDescriptor(sid)
	if err != nil {
		return err
	}
	userBlob := wtFwpByteBlob{size: descriptor.Length(), data: (*byte)(unsafe.Pointer(descriptor))}
	defer runtime.KeepAlive(descriptor)

	session := wtFwpmSession0{displayData: *display, flags: sessionDynamic}
	var engine uintptr
	if err := fwpmEngineOpen0(nil, cRPC_C_AUTHN_WINNT, nil, &session, unsafe.Pointer(&engine)); err != nil {
		return err
	}
	sublayer, err := windows.GenerateGUID()
	if err == nil {
		err = fwpmSubLayerAdd0(engine, &wtFwpmSublayer0{subLayerKey: sublayer, displayData: *display, weight: 0xffff}, 0)
	}
	if err != nil {
		return errors.Join(err, fwpmEngineClose0(engine))
	}
	block := func(layer windows.GUID, conditions ...wtFwpmFilterCondition0) error {
		filter := wtFwpmFilter0{displayData: *display, layerKey: layer, subLayerKey: sublayer, weight: filterWeight(15),
			numFilterConditions: uint32(len(conditions)), filterCondition: &conditions[0], action: wtFwpmAction0{_type: cFWP_ACTION_BLOCK}}
		var id uint64
		return fwpmFilterAdd0(engine, &filter, 0, &id)
	}
	var failed error
	for _, layer := range []windows.GUID{cFWPM_LAYER_ALE_AUTH_CONNECT_V4, layerConnectV6} {
		failed = errors.Join(failed, block(layer, uint8Condition(cFWPM_CONDITION_IP_PROTOCOL, uint8(cIPPROTO_UDP)), uint16Condition(cFWPM_CONDITION_IP_REMOTE_PORT, 443),
			blobCondition(cFWPM_CONDITION_ALE_APP_ID, cFWP_BYTE_BLOB_TYPE, unsafe.Pointer(app)),
			blobCondition(cFWPM_CONDITION_ALE_USER_ID, cFWP_SECURITY_DESCRIPTOR_TYPE, unsafe.Pointer(&userBlob))))
	}
	for _, connection := range connections {
		remote := connection.Remote.Addr().As16()
		failed = errors.Join(failed, block(layerConnectV6, protocol(), blobCondition(cFWPM_CONDITION_IP_REMOTE_ADDRESS, cFWP_BYTE_ARRAY16_TYPE, unsafe.Pointer(&remote)),
			uint16Condition(cFWPM_CONDITION_IP_REMOTE_PORT, connection.Remote.Port()), uint16Condition(cFWPM_CONDITION_IP_LOCAL_PORT, connection.Local.Port())))
		runtime.KeepAlive(&remote)
	}
	time.AfterFunc(endHold, func() { _ = fwpmEngineClose0(engine) })
	return failed
}
