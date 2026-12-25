package derpquic

import (
	"crypto/tls"
	"net"
	"testing"
	"time"

	"github.com/quic-go/quic-go"

	"github.com/pinksaucepasta/paperboat/shared/quicprobe"
)

// The control plane checks a server's QUIC ports with quicprobe: a real listener answers it, and its answer to one probe is none to another.
func TestQUICListenerAnswersTheReachabilityProbe(t *testing.T) {
	socket, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	listener, err := quic.Listen(socket, &tls.Config{NextProtos: []string{"test"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	client, err := net.Dial("udp", socket.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	request := quicprobe.Request()
	if _, err = client.Write(request); err != nil {
		t.Fatal(err)
	}
	_ = client.SetReadDeadline(time.Now().Add(10 * time.Second))
	answer := make([]byte, 1500)
	n, err := client.Read(answer)
	if err != nil || !quicprobe.Answers(request, answer[:n]) {
		t.Fatalf("a QUIC listener answered %x, %v", answer[:n], err)
	}
	if quicprobe.Answers(quicprobe.Request(), answer[:n]) || quicprobe.Answers(request, request) || quicprobe.Answers(request, nil) {
		t.Fatal("something else passed for the answer")
	}
}
