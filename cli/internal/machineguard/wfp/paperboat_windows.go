//go:build windows

// Package wfp adapts the MIT-licensed WireGuard for Windows WFP ABI bindings
// in this directory to Paperboat's persistent loopback guard.
package wfp

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"runtime"
	"slices"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

type Lease struct{ IP, SID string }
type wfpObjectInstaller func(uintptr) error

var sublayerKey = windows.GUID{Data1: 0x70617065, Data2: 0x7262, Data3: 0x4f61, Data4: [8]byte{0xb4, 0x2d, 0x77, 0x66, 0x70, 0x2d, 0x30, 0x32}}

const alreadyExists windows.Errno = 0x80320009

// Apply makes the leases, protected ranges and browser gateway the whole installed policy: in one WFP transaction
// it retires every filter in the Paperboat sublayer, then installs the desired ones, so a lease that is no longer
// in leases leaves no filter behind (the nft table of server_linux.go and the PF anchor of protection_darwin.go
// are replaced the same way).
func Apply(leases []Lease, loopbackCIDR string, protectedValues ...string) error {
	policy, err := desiredPolicy(leases, loopbackCIDR, protectedValues...)
	if err != nil {
		return err
	}
	var engine uintptr
	if err := fwpmEngineOpen0(nil, cRPC_C_AUTHN_WINNT, nil, nil, unsafe.Pointer(&engine)); err != nil {
		return err
	}
	defer fwpmEngineClose0(engine)
	return runTransaction(engine, policy)
}

// desiredPolicy validates the ranges and returns the whole policy as one transaction operation, so a test can read
// back exactly what Apply installs and then abort.
func desiredPolicy(leases []Lease, loopbackCIDR string, protectedValues ...string) (wfpObjectInstaller, error) {
	parsedPrefix, parseErr := netip.ParsePrefix(loopbackCIDR)
	protectedPrefixes := []netip.Prefix{}
	seenProtected := make(map[netip.Prefix]bool)
	for _, value := range append([]string{loopbackCIDR}, protectedValues...) {
		prefix, prefixErr := netip.ParsePrefix(value)
		if prefixErr != nil || !prefix.Addr().Is4() || prefix.Bits() != 16 || prefix != prefix.Masked() {
			return nil, errors.New("invalid Paperboat WFP protected loopback range")
		}
		if !seenProtected[prefix] {
			seenProtected[prefix] = true
			protectedPrefixes = append(protectedPrefixes, prefix)
		}
	}
	if parseErr != nil || parsedPrefix.String() != "127.100.0.0/16" || !parsedPrefix.Addr().Is4() || parsedPrefix.Bits() != 16 {
		return nil, errors.New("invalid Paperboat WFP loopback configuration")
	}
	return func(engine uintptr) error {
		if err := removeSublayerFilters(context.Background(), engine, []windows.GUID{sublayerKey}); err != nil {
			return fmt.Errorf("retire installed filters: %w", err)
		}
		if err := ensureBase(engine); err != nil {
			return fmt.Errorf("base objects: %w", err)
		}
		app, err := getCurrentProcessAppID()
		if err != nil {
			return err
		}
		defer fwpmFreeMemory0(unsafe.Pointer(&app))
		system, _ := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
		systemSD, err := sidDescriptor(system)
		if err != nil {
			return err
		}
		systemBlob := wtFwpByteBlob{size: systemSD.Length(), data: (*byte)(unsafe.Pointer(systemSD))}
		prefixBytes := parsedPrefix.Addr().As4()
		prefix := wtFwpV4AddrAndMask{addr: binary.BigEndian.Uint32(prefixBytes[:]), mask: 0xffff0000}
		if err = addRule(engine, "paperboat-in-permit", cFWPM_LAYER_ALE_AUTH_RECV_ACCEPT_V4, cFWP_ACTION_PERMIT, 14, []wtFwpmFilterCondition0{protocol(), addrCondition(cFWPM_CONDITION_IP_LOCAL_ADDRESS, &prefix), blobCondition(cFWPM_CONDITION_ALE_APP_ID, cFWP_BYTE_BLOB_TYPE, unsafe.Pointer(app)), blobCondition(cFWPM_CONDITION_ALE_USER_ID, cFWP_SECURITY_DESCRIPTOR_TYPE, unsafe.Pointer(&systemBlob))}); err != nil {
			return fmt.Errorf("inbound app permit: %w", err)
		}
		// The public browser gateway has a stable address even when the native range changes.
		gatewayBytes := netip.MustParseAddr("127.100.0.1").As4()
		gatewayAddress := binary.BigEndian.Uint32(gatewayBytes[:])
		for _, port := range []uint16{80, 443} {
			if err = addRule(engine, fmt.Sprintf("paperboat-browser-in-permit-%d", port), cFWPM_LAYER_ALE_AUTH_RECV_ACCEPT_V4, cFWP_ACTION_PERMIT, 14, []wtFwpmFilterCondition0{protocol(), uint32Condition(cFWPM_CONDITION_IP_LOCAL_ADDRESS, gatewayAddress), uint16Condition(cFWPM_CONDITION_IP_LOCAL_PORT, port), blobCondition(cFWPM_CONDITION_ALE_APP_ID, cFWP_BYTE_BLOB_TYPE, unsafe.Pointer(app)), blobCondition(cFWPM_CONDITION_ALE_USER_ID, cFWP_SECURITY_DESCRIPTOR_TYPE, unsafe.Pointer(&systemBlob))}); err != nil {
				return fmt.Errorf("browser inbound app permit: %w", err)
			}
			// Any local user may connect: the gateway attributes the connection and answers a user without a daemon with
			// the refusal page (gateway_route_windows.go handoff); the range's connect block would fail it with WSAEACCES first.
			if err = addRule(engine, fmt.Sprintf("paperboat-browser-out-permit-%d", port), cFWPM_LAYER_ALE_AUTH_CONNECT_V4, cFWP_ACTION_PERMIT, 14, []wtFwpmFilterCondition0{protocol(), uint32Condition(cFWPM_CONDITION_IP_REMOTE_ADDRESS, gatewayAddress), uint16Condition(cFWPM_CONDITION_IP_REMOTE_PORT, port)}); err != nil {
				return fmt.Errorf("browser outbound permit: %w", err)
			}
		}
		if err = addDNSRules(engine, app, &systemBlob); err != nil {
			return err
		}
		runtime.KeepAlive(systemSD)
		runtime.KeepAlive(systemBlob)
		for _, blockedPrefix := range protectedPrefixes {
			bytes := blockedPrefix.Addr().As4()
			blocked := wtFwpV4AddrAndMask{addr: binary.BigEndian.Uint32(bytes[:]), mask: 0xffff0000}
			second := int(bytes[1])
			if err = addRule(engine, fmt.Sprintf("paperboat-in-block-%d", second), cFWPM_LAYER_ALE_AUTH_RECV_ACCEPT_V4, cFWP_ACTION_BLOCK, 12, []wtFwpmFilterCondition0{protocol(), addrCondition(cFWPM_CONDITION_IP_LOCAL_ADDRESS, &blocked)}); err != nil {
				return fmt.Errorf("inbound block: %w", err)
			}
			if err = addRule(engine, fmt.Sprintf("paperboat-out-block-%d", second), cFWPM_LAYER_ALE_AUTH_CONNECT_V4, cFWP_ACTION_BLOCK, 12, []wtFwpmFilterCondition0{protocol(), addrCondition(cFWPM_CONDITION_IP_REMOTE_ADDRESS, &blocked)}); err != nil {
				return fmt.Errorf("outbound block: %w", err)
			}
			runtime.KeepAlive(blocked)
		}
		seen := map[string]bool{}
		for _, lease := range leases {
			key := lease.IP + "\x00" + lease.SID
			if seen[key] {
				continue
			}
			seen[key] = true
			// An invalid lease is skipped, not fatal: one bad lease failed the whole transaction, and with it the
			// policy of every OS user on the machine, on every later apply too. Skipped, it fails closed for that
			// lease alone (the range's connect block stays in force for its address). A failing filter add stays
			// fatal: it is not specific to the lease.
			ip, parseErr := netip.ParseAddr(lease.IP)
			sid, sidErr := windows.StringToSid(lease.SID)
			if parseErr != nil || !ip.Is4() || sidErr != nil {
				slog.Warn("machine guard skipped an invalid lease", "ip", lease.IP, "error", errors.Join(parseErr, sidErr))
				continue
			}
			sd, sdErr := sidDescriptor(sid)
			if sdErr != nil {
				slog.Warn("machine guard skipped a lease it cannot build a descriptor for", "ip", lease.IP, "error", sdErr)
				continue
			}
			address := binary.BigEndian.Uint32(ip.AsSlice())
			sdBlob := wtFwpByteBlob{size: sd.Length(), data: (*byte)(unsafe.Pointer(sd))}
			conditions := []wtFwpmFilterCondition0{protocol(), uint32Condition(cFWPM_CONDITION_IP_REMOTE_ADDRESS, address), blobCondition(cFWPM_CONDITION_ALE_USER_ID, cFWP_SECURITY_DESCRIPTOR_TYPE, unsafe.Pointer(&sdBlob))}
			if err = addRule(engine, "paperboat-user-"+lease.IP, cFWPM_LAYER_ALE_AUTH_CONNECT_V4, cFWP_ACTION_PERMIT, 15, conditions, key); err != nil {
				return err
			}
			runtime.KeepAlive(sd)
			runtime.KeepAlive(sdBlob)
		}
		runtime.KeepAlive(prefix)
		runtime.KeepAlive(app)
		return nil
	}, nil
}

// dnsAddress is the local DNS server for Services names (localdns, served by the guard on port 53 over UDP and TCP).
var dnsAddress = func() uint32 { b := netip.MustParseAddr("127.100.0.53").As4(); return binary.BigEndian.Uint32(b[:]) }()

// addDNSRules lets every local user (the DNS Client service sends NRPT queries as NETWORK SERVICE) query the guard's
// DNS server, and lets only the guard receive on its address: the range's TCP block already covers TCP, but nothing
// blocks UDP, so without the UDP block any user could bind 127.100.0.53:53 first and answer Services names.
func addDNSRules(engine uintptr, app *wtFwpByteBlob, system *wtFwpByteBlob) error {
	udp := uint8Condition(cFWPM_CONDITION_IP_PROTOCOL, uint8(cIPPROTO_UDP))
	if err := addRule(engine, "paperboat-dns-out-permit-tcp", cFWPM_LAYER_ALE_AUTH_CONNECT_V4, cFWP_ACTION_PERMIT, 14, []wtFwpmFilterCondition0{protocol(), uint32Condition(cFWPM_CONDITION_IP_REMOTE_ADDRESS, dnsAddress), uint16Condition(cFWPM_CONDITION_IP_REMOTE_PORT, 53)}); err != nil {
		return fmt.Errorf("DNS outbound permit: %w", err)
	}
	if err := addRule(engine, "paperboat-dns-in-permit-udp", cFWPM_LAYER_ALE_AUTH_RECV_ACCEPT_V4, cFWP_ACTION_PERMIT, 14, []wtFwpmFilterCondition0{udp, uint32Condition(cFWPM_CONDITION_IP_LOCAL_ADDRESS, dnsAddress), uint16Condition(cFWPM_CONDITION_IP_LOCAL_PORT, 53), blobCondition(cFWPM_CONDITION_ALE_APP_ID, cFWP_BYTE_BLOB_TYPE, unsafe.Pointer(app)), blobCondition(cFWPM_CONDITION_ALE_USER_ID, cFWP_SECURITY_DESCRIPTOR_TYPE, unsafe.Pointer(system))}); err != nil {
		return fmt.Errorf("DNS inbound app permit: %w", err)
	}
	if err := addRule(engine, "paperboat-dns-in-block-udp", cFWPM_LAYER_ALE_AUTH_RECV_ACCEPT_V4, cFWP_ACTION_BLOCK, 12, []wtFwpmFilterCondition0{udp, uint32Condition(cFWPM_CONDITION_IP_LOCAL_ADDRESS, dnsAddress)}); err != nil {
		return fmt.Errorf("DNS inbound block: %w", err)
	}
	return nil
}

func ensureBase(engine uintptr) error {
	name, _ := createWtFwpmDisplayData0("Paperboat machine guard", "Persistent protected machine-name policy")
	sub := wtFwpmSublayer0{subLayerKey: sublayerKey, displayData: *name, flags: cFWPM_SUBLAYER_FLAG_PERSISTENT, weight: 0xffff}
	if err := fwpmSubLayerAdd0(engine, &sub, 0); err != nil && !isCode(err, uint32(alreadyExists)) {
		return fmt.Errorf("sublayer: %w (%T %#v)", err, err, err)
	}
	return nil
}
func addRule(engine uintptr, name string, layer windows.GUID, action wtFwpActionType, weight uint8, conditions []wtFwpmFilterCondition0, keyMaterial ...string) error {
	trace("add " + name)
	display, err := createWtFwpmDisplayData0(name, "")
	if err != nil {
		return err
	}
	keyValue := name
	if len(keyMaterial) > 0 {
		keyValue = keyMaterial[0]
	}
	key := guidFor(keyValue)
	filter := wtFwpmFilter0{filterKey: key, displayData: *display, flags: cFWPM_FILTER_FLAG_PERSISTENT | cFWPM_FILTER_FLAG_CLEAR_ACTION_RIGHT, layerKey: layer, subLayerKey: sublayerKey, weight: filterWeight(weight), numFilterConditions: uint32(len(conditions)), action: wtFwpmAction0{_type: action}}
	if len(conditions) > 0 {
		filter.filterCondition = &conditions[0]
	}
	var id uint64
	err = fwpmFilterAdd0(engine, &filter, 0, &id)
	trace("added " + name)
	if isCode(err, uint32(alreadyExists)) {
		return nil
	}
	return err
}
func guidFor(value string) windows.GUID {
	sum := sha256.Sum256([]byte(value))
	sum[6] = sum[6]&0x0f | 0x40
	sum[8] = sum[8]&0x3f | 0x80
	return windows.GUID{Data1: binary.LittleEndian.Uint32(sum[0:4]), Data2: binary.LittleEndian.Uint16(sum[4:6]), Data3: binary.LittleEndian.Uint16(sum[6:8]), Data4: [8]byte(sum[8:16])}
}
func protocol() wtFwpmFilterCondition0 {
	return uint8Condition(cFWPM_CONDITION_IP_PROTOCOL, uint8(cIPPROTO_TCP))
}
func uint8Condition(key windows.GUID, v uint8) wtFwpmFilterCondition0 {
	return wtFwpmFilterCondition0{fieldKey: key, matchType: cFWP_MATCH_EQUAL, conditionValue: wtFwpConditionValue0{_type: cFWP_UINT8, value: uintptr(v)}}
}
func uint32Condition(key windows.GUID, v uint32) wtFwpmFilterCondition0 {
	return wtFwpmFilterCondition0{fieldKey: key, matchType: cFWP_MATCH_EQUAL, conditionValue: wtFwpConditionValue0{_type: cFWP_UINT32, value: uintptr(v)}}
}
func uint16Condition(key windows.GUID, v uint16) wtFwpmFilterCondition0 {
	return wtFwpmFilterCondition0{fieldKey: key, matchType: cFWP_MATCH_EQUAL, conditionValue: wtFwpConditionValue0{_type: cFWP_UINT16, value: uintptr(v)}}
}
func addrCondition(key windows.GUID, v *wtFwpV4AddrAndMask) wtFwpmFilterCondition0 {
	return wtFwpmFilterCondition0{fieldKey: key, matchType: cFWP_MATCH_EQUAL, conditionValue: wtFwpConditionValue0{_type: cFWP_V4_ADDR_MASK, value: uintptr(unsafe.Pointer(v))}}
}
func blobCondition(key windows.GUID, kind wtFwpDataType, v unsafe.Pointer) wtFwpmFilterCondition0 {
	return wtFwpmFilterCondition0{fieldKey: key, matchType: cFWP_MATCH_EQUAL, conditionValue: wtFwpConditionValue0{_type: kind, value: uintptr(v)}}
}
func sidDescriptor(sid *windows.SID) (*windows.SECURITY_DESCRIPTOR, error) {
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{AccessPermissions: cFWP_ACTRL_MATCH_FILTER, AccessMode: windows.GRANT_ACCESS, Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_USER, TrusteeValue: windows.TrusteeValueFromSID(sid)}}}, nil)
	runtime.KeepAlive(sid) // TrusteeValue is a uintptr the GC does not see
	if err != nil {
		return nil, err
	}
	sd, err := windows.NewSecurityDescriptor()
	if err != nil {
		return nil, err
	}
	if err = sd.SetDACL(acl, true, false); err != nil {
		return nil, err
	}
	relative, err := sd.ToSelfRelative()
	runtime.KeepAlive(acl) // sd holds acl as a raw pointer the GC does not see
	return relative, err
}

var (
	filterDeleteProc   = windows.NewLazySystemDLL("fwpuclnt.dll").NewProc("FwpmFilterDeleteByKey0")
	sublayerDeleteProc = windows.NewLazySystemDLL("fwpuclnt.dll").NewProc("FwpmSubLayerDeleteByKey0")
)

// Remove retires every filter in the exact Paperboat sublayer, including
// interrupted leases whose reservation journal was lost. No foreign sublayer
// is changed. Enumeration and deletion share one WFP transaction.
func Remove(ctx context.Context) (resultErr error) {
	var engine uintptr
	if err := fwpmEngineOpen0(nil, cRPC_C_AUTHN_WINNT, nil, nil, unsafe.Pointer(&engine)); err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, fwpmEngineClose0(engine)) }()
	return runTransaction(engine, func(engine uintptr) error {
		if err := removeSublayerFilters(ctx, engine, []windows.GUID{sublayerKey}); err != nil {
			return err
		}
		result, _, _ := sublayerDeleteProc.Call(engine, uintptr(unsafe.Pointer(&sublayerKey)))
		if result != 0 && !notFound(result) {
			return windows.Errno(result)
		}
		return nil
	})
}

// WFP snapshots return at most 128 pointers per page. The scan limit permits
// the guard's bounded lease/range filters plus ordinary system firewall state;
// larger inventories fail closed instead of allowing unbounded teardown.
func sublayerFilterKeys(ctx context.Context, engine uintptr, owned []windows.GUID) (keys []windows.GUID, resultErr error) {
	var handle uintptr
	result, _, _ := filterCreateEnumProc.Call(engine, 0, uintptr(unsafe.Pointer(&handle)))
	if result != 0 {
		return nil, windows.Errno(result)
	}
	defer func() {
		result, _, _ := filterDestroyEnumProc.Call(engine, handle)
		if result != 0 {
			resultErr = errors.Join(resultErr, windows.Errno(result))
		}
	}()
	const pageSize = 128
	const maximumFilters = 65536
	for scanned := uint32(0); ; {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var entries **wtFwpmFilter0
		var count uint32
		result, _, _ := filterEnumProc.Call(engine, handle, pageSize, uintptr(unsafe.Pointer(&entries)), uintptr(unsafe.Pointer(&count)))
		pageErr := func() error {
			if entries != nil {
				defer fwpmFreeMemory0(unsafe.Pointer(&entries))
			}
			if result != 0 {
				return windows.Errno(result)
			}
			if count > pageSize || count > maximumFilters-scanned || count > 0 && entries == nil {
				return errors.New("WFP filter inventory exceeds its teardown bound")
			}
			for _, filter := range unsafe.Slice(entries, int(count)) {
				if filter == nil {
					return errors.New("invalid WFP filter inventory")
				}
				if slices.Contains(owned, filter.subLayerKey) {
					keys = append(keys, filter.filterKey)
				}
			}
			return nil
		}()
		if pageErr != nil {
			return nil, pageErr
		}
		scanned += count
		if count < pageSize {
			return keys, nil
		}
	}
}

// removeSublayerFilters deletes every filter of the owned sublayers in the caller's transaction.
func removeSublayerFilters(ctx context.Context, engine uintptr, owned []windows.GUID) error {
	keys, err := sublayerFilterKeys(ctx, engine, owned)
	if err != nil {
		return err
	}
	for i := range keys {
		result, _, _ := filterDeleteProc.Call(engine, uintptr(unsafe.Pointer(&keys[i])))
		if result != 0 && !notFound(result) {
			return windows.Errno(result)
		}
	}
	return nil
}

var (
	filterCreateEnumProc  = windows.NewLazySystemDLL("fwpuclnt.dll").NewProc("FwpmFilterCreateEnumHandle0")
	filterEnumProc        = windows.NewLazySystemDLL("fwpuclnt.dll").NewProc("FwpmFilterEnum0")
	filterDestroyEnumProc = windows.NewLazySystemDLL("fwpuclnt.dll").NewProc("FwpmFilterDestroyEnumHandle0")
)

func notFound(result uintptr) bool {
	value := uint32(result)
	return value == 0x80320007 || value == 0x80320003 || value == 0x80320002 || value == 0x20000007 || value == 0x20000003 || value == 0x20000002
}
func isCode(err error, code uint32) bool {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	value := uint32(errno)
	return value == code || value == 0x20000000|(code&0xff)
}
