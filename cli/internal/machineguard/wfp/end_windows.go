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

// FWPM_LAYER_OUTBOUND_TRANSPORT_V4 and _V6, fwpmu.h
var (
	layerOutboundV4 = windows.GUID{Data1: 0x09e61aea, Data2: 0xd214, Data3: 0x46e2, Data4: [8]byte{0x9b, 0x21, 0xb2, 0x6b, 0x0b, 0x2f, 0x28, 0xc8}}
	layerOutboundV6 = windows.GUID{Data1: 0xe1735bde, Data2: 0x013f, Data3: 0x4655, Data4: [8]byte{0xb3, 0x51, 0xa4, 0x9e, 0x15, 0x76, 0x2d, 0xf0}}
)

// End blocks exactly these connections, and what goes out to UDP port 443 (HTTP/3) from the local UDP ports in quic, for
// endHold, in a filter session of its own that leaves nothing behind. HTTP/3 is stopped where packets go out: the connect
// layer does not judge a UDP flow again that it has let through.
func End(quic []uint16, connections []Connection) error {
	if len(quic)+len(connections) == 0 {
		return nil
	}
	display, err := createWtFwpmDisplayData0("Paperboat exit node switch", "Ends connections a browser opened before the exit node was turned on")
	if err != nil {
		return err
	}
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
	if len(quic) > 0 {
		conditions := []wtFwpmFilterCondition0{uint8Condition(cFWPM_CONDITION_IP_PROTOCOL, uint8(cIPPROTO_UDP)), uint16Condition(cFWPM_CONDITION_IP_REMOTE_PORT, 443)}
		for _, port := range quic { // conditions on one field: any of them
			conditions = append(conditions, uint16Condition(cFWPM_CONDITION_IP_LOCAL_PORT, port))
		}
		failed = errors.Join(block(layerOutboundV4, conditions...), block(layerOutboundV6, conditions...))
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
