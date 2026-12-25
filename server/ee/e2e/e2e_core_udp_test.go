package e2e

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"
)

// e2eUDPEcho answers every packet with itself; the reply goes to the address the packet came from.
const e2eUDPEcho = `import socket
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
s.bind(("127.0.0.1", 8083))
while True:
    d, a = s.recvfrom(65535)
    s.sendto(d, a)`

// assertUDP sends packets from outside, without pb, to a public UDP tunnel of the second machine. The tunnel is made in
// the first phase and kept, so every later phase proves the same port answers again after the restart it follows.
func (e *e2eCore) assertUDP(phase string) {
	if e.previous != "" { // the previous release's pb has no UDP tunnels
		return
	}
	b := e.machines[1]
	if e.udpPort == 0 {
		e.step(fmt.Sprintf("%s: public UDP tunnel of %s", phase, b), func() error {
			if _, err := e.run(time.Minute, "docker", "exec", "-d", "-u", "pbt", e.ctr(b), "python3", "-c", e2eUDPEcho); err != nil {
				return err
			}
			out, err := e.createPublication(b, []string{"tunnel", "create", "e2e-udp", "--udp", "8083", "--json"})
			if err != nil {
				return err
			}
			var made struct {
				Route struct {
					Port int `json:"public_udp_port"`
				}
			}
			if err := json.Unmarshal([]byte(out), &made); err != nil || made.Route.Port == 0 {
				return fmt.Errorf("pb tunnel create --udp printed no public port (%v): %s", err, lastBytes(out, 400))
			}
			e.udpPort = made.Route.Port
			return nil
		})
	}
	e.step(fmt.Sprintf("%s: UDP packets through the edge to %s", phase, b), func() error {
		if err := waitFor(routeReturnsWithin, func() error { return e.udpEcho(16) }); err != nil {
			return err
		}
		// Whole packets up to a 1500-byte link's largest, each of 20 clients at once getting its own back.
		failures := make(chan error, 20)
		var clients sync.WaitGroup
		for range cap(failures) {
			clients.Go(func() {
				if err := e.udpEcho(1, 512, 1200, 1350, 1472); err != nil {
					failures <- err
				}
			})
		}
		clients.Wait()
		close(failures)
		return <-failures
	})
}

// udpEcho is one client: a socket of its own that wants each packet back unchanged. A lost packet is sent again twice,
// as UDP programs do.
func (e *e2eCore) udpEcho(sizes ...int) error {
	// From loopback: the edge drops packets from its host's own network addresses, a forged one could make two tunnels
	// answer each other forever.
	dialer := net.Dialer{LocalAddr: &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}}
	return echoed(dialer, net.JoinHostPort(e.gateway, strconv.Itoa(e.udpPort)), sizes...)
}

func echoed(dialer net.Dialer, address string, sizes ...int) error {
	conn, err := dialer.Dial("udp", address)
	if err != nil {
		return err
	}
	defer conn.Close()
	for _, size := range sizes {
		packet, answer := make([]byte, size), make([]byte, 65535)
		_, _ = rand.Read(packet)
		for try := 1; ; try++ {
			if _, err := conn.Write(packet); err != nil {
				return err
			}
			_ = conn.SetReadDeadline(time.Now().Add(time.Second))
			n, err := conn.Read(answer)
			if err == nil && bytes.Equal(answer[:n], packet) {
				break
			}
			if try == 3 {
				return fmt.Errorf("a %d-byte UDP packet did not come back (%d bytes, %v)", size, n, err)
			}
		}
	}
	return nil
}
