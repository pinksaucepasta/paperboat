// Package smtpmailtest is a mail server for tests: it speaks TLS and enough SMTP for one mail per connection.
package smtpmailtest

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"io"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"
)

// Host is the name on the server's certificate.
const Host = "mail.example.test"

// Server is reached with Dial and trusted with Roots.
type Server struct {
	// Replies overrides the answer to a verb ("DATA." is the answer to the finished mail, "" hangs up instead of answering).
	Replies    map[string]string
	NoStartTLS bool
	Commands   chan string // every line after TLS and sign-in, and "plain:"+line before TLS
	Mails      chan string
	Roots      *x509.CertPool
	address    string
}

// Start runs a server until the test ends. With implicit TLS comes first (port 465), otherwise after STARTTLS (587).
func Start(t *testing.T, implicit bool, change func(*Server)) *Server {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{Host}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	raw, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := x509.ParseCertificate(raw)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	s := &Server{Commands: make(chan string, 100), Mails: make(chan string, 10), Roots: x509.NewCertPool(), address: listener.Addr().String()}
	s.Roots.AddCert(certificate)
	if change != nil {
		change(s)
	}
	config := &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{raw}, PrivateKey: key}}}
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			go s.serve(connection, config, implicit)
		}
	}()
	return s
}

// Dial connects to the server, whatever address it is given.
func (s *Server) Dial(ctx context.Context, network, _ string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, network, s.address)
}

func (s *Server) serve(connection net.Conn, config *tls.Config, secure bool) {
	defer func() { _ = connection.Close() }()
	if secure {
		connection = tls.Server(connection, config)
	}
	lines := bufio.NewReader(connection)
	say := func(verb, fallback string) bool {
		reply, changed := s.Replies[verb]
		if !changed {
			reply = fallback
		}
		_, err := io.WriteString(connection, reply+"\r\n")
		return err == nil && reply != ""
	}
	if !say("greeting", "220 ready") {
		return
	}
	for {
		line, err := lines.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimSpace(line)
		verb, _, _ := strings.Cut(strings.ToUpper(line), " ")
		if !secure {
			line = "plain:" + line
		}
		s.Commands <- line
		ok := true
		switch verb {
		case "EHLO":
			offer := "250-mail.example.test\r\n250 AUTH PLAIN"
			if !secure && !s.NoStartTLS {
				offer = "250-mail.example.test\r\n250 STARTTLS"
			}
			ok = say(verb, offer)
		case "STARTTLS":
			if s.NoStartTLS {
				_ = say(verb, "502 no")
				continue
			}
			ok = say(verb, "220 go")
			connection, secure = tls.Server(connection, config), true
			lines = bufio.NewReader(connection)
		case "AUTH":
			ok = say(verb, "235 welcome")
		case "DATA":
			if ok = say(verb, "354 go on"); !ok || s.Replies[verb] != "" {
				continue
			}
			var content strings.Builder
			for {
				line, err := lines.ReadString('\n')
				if err != nil {
					return
				}
				if line == ".\r\n" {
					break
				}
				content.WriteString(strings.TrimPrefix(line, "."))
			}
			s.Mails <- content.String()
			ok = say("DATA.", "250 taken")
		default:
			ok = say(verb, "250 ok")
		}
		if !ok {
			return
		}
	}
}
