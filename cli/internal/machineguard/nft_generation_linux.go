//go:build linux

package machineguard

import (
	"encoding/binary"
	"errors"
	"time"

	"golang.org/x/sys/unix"
)

// nftGeneration reads the kernel's nf_tables change counter for this network namespace: every committed change to any
// table moves it, whichever program made it. One request on a netlink socket, where `nft list` is a process.
// A var for the tests that put a fake nft on PATH.
var nftGeneration = func() (uint32, error) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_NETFILTER)
	if err != nil {
		return 0, err
	}
	defer unix.Close(fd)
	timeout := unix.NsecToTimeval(int64(2 * time.Second))
	if err := unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &timeout); err != nil {
		return 0, err
	}
	request := make([]byte, unix.NLMSG_HDRLEN+4) // the 4 bytes are struct nfgenmsg: no family, version 0
	binary.NativeEndian.PutUint32(request[0:], uint32(len(request)))
	binary.NativeEndian.PutUint16(request[4:], unix.NFNL_SUBSYS_NFTABLES<<8|unix.NFT_MSG_GETGEN)
	binary.NativeEndian.PutUint16(request[6:], unix.NLM_F_REQUEST)
	if err := unix.Sendto(fd, request, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return 0, err
	}
	reply := make([]byte, 4096)
	n, _, err := unix.Recvfrom(fd, reply, 0)
	if err != nil {
		return 0, err
	}
	return parseNftGeneration(reply[:n])
}

// parseNftGeneration takes NFTA_GEN_ID out of an NFT_MSG_NEWGEN answer; a refusal (no CAP_NET_ADMIN) is an error.
func parseNftGeneration(message []byte) (uint32, error) {
	const attributes = unix.NLMSG_HDRLEN + 4
	if len(message) < attributes || binary.NativeEndian.Uint16(message[4:]) != unix.NFNL_SUBSYS_NFTABLES<<8|unix.NFT_MSG_NEWGEN {
		return 0, errors.New("nf_tables did not report its generation")
	}
	for rest := message[attributes:]; len(rest) >= 4; {
		length := int(binary.NativeEndian.Uint16(rest))
		if length < 4 || length > len(rest) {
			break
		}
		if binary.NativeEndian.Uint16(rest[2:]) == unix.NFTA_GEN_ID && length >= 8 {
			return binary.BigEndian.Uint32(rest[4:]), nil
		}
		rest = rest[min((length+3)&^3, len(rest)):]
	}
	return 0, errors.New("nf_tables reported no generation")
}
