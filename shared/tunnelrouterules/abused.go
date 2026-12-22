package tunnelrouterules

import (
	"fmt"
	"net"
	"strconv"
)

// abusedServices are the UDP services attackers bounce floods off: a small packet with a forged sender makes them send
// a large answer to the victim. All are named in https://www.cisa.gov/news-events/alerts/2014/01/17/udp-based-amplification-attacks
// Their owner may share them, after confirming it once.
var abusedServices = map[int]string{
	17: "QOTD", 19: "CharGEN", 53: "DNS", 69: "TFTP", 111: "Portmap", 123: "NTP", 137: "NetBIOS", 161: "SNMP", 389: "CLDAP",
	520: "RIP", 1900: "SSDP", 3702: "WS-Discovery", 5353: "mDNS", 11211: "Memcached",
}

// AbusedService is the warning an owner confirms before the local UDP service at address (host:port) gets a public
// address; empty for any other service.
func AbusedService(address string) string {
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		return ""
	}
	n, _ := strconv.Atoi(port)
	service, listed := abusedServices[n]
	if !listed {
		return ""
	}
	return fmt.Sprintf("Local port %d on your machine is usually %s, a service that is often abused to flood other people: a small request with a forged sender makes it send them a large answer. Share it only if you mean to.", n, service)
}
