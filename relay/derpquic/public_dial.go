package derpquic

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
	"golang.org/x/net/proxy"
)

// dialPublicTLS opens the relay's TLS on the node's public port: named through the client's proxy, or address directly. It
// dials by hand because net/http drops the protocol list of a WebSocket request, and the protocol is what tells an edge on
// that port whose connection this is.
func dialPublicTLS(ctx context.Context, config *tls.Config, named, address string, proxied func(*http.Request) (*url.URL, error)) (net.Conn, error) {
	via, err := proxied(&http.Request{Method: http.MethodGet, URL: &url.URL{Scheme: "https", Host: named}, Host: named, Header: http.Header{}})
	if err != nil {
		return nil, fmt.Errorf("relay proxy: %w", err)
	}
	config = config.Clone()
	config.NextProtos = []string{nodemesh.RelayWSSALPN}
	if config.ServerName == "" {
		config.ServerName, _, _ = net.SplitHostPort(named)
	}
	if via == nil {
		// A name (no verified address) is dialed at the address it last verified at, as every other dial to it.
		return httptransport.CachedDialTLS((&net.Dialer{}).DialContext, config)(ctx, "tcp", address)
	}
	conn, err := connectThrough(ctx, via, named)
	if err != nil {
		return nil, err
	}
	secured := tls.Client(conn, config)
	if err := secured.HandshakeContext(ctx); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return secured, nil
}

// connectThrough opens a connection to address through an http, https or SOCKS5 proxy.
func connectThrough(ctx context.Context, via *url.URL, address string) (net.Conn, error) {
	port := "80"
	switch via.Scheme {
	case "http":
	case "https":
		port = "443"
	default:
		socks, err := proxy.FromURL(via, &net.Dialer{})
		if err != nil {
			return nil, fmt.Errorf("relay proxy: %w", err)
		}
		dialer, ok := socks.(proxy.ContextDialer)
		if !ok {
			return nil, fmt.Errorf("relay proxy: %s is not supported", via.Scheme)
		}
		return dialer.DialContext(ctx, "tcp", address)
	}
	if via.Port() != "" {
		port = via.Port()
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(via.Hostname(), port))
	if err != nil {
		return nil, fmt.Errorf("relay proxy: %w", err)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	opened, err := askProxy(ctx, conn, via, address)
	if !stop() && err == nil {
		err = ctx.Err()
	}
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("relay proxy: %w", err)
	}
	return opened, nil
}

// askProxy sends the CONNECT and returns the connection once it is open.
func askProxy(ctx context.Context, conn net.Conn, via *url.URL, address string) (net.Conn, error) {
	if via.Scheme == "https" {
		secured := tls.Client(conn, &tls.Config{MinVersion: tls.VersionTLS12, ServerName: via.Hostname()})
		if err := secured.HandshakeContext(ctx); err != nil {
			return nil, err
		}
		conn = secured
	}
	request := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: address}, Host: address, Header: http.Header{}}
	if user := via.User; user != nil {
		password, _ := user.Password()
		request.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(user.Username()+":"+password)))
	}
	if err := request.Write(conn); err != nil {
		return nil, err
	}
	answer := bufio.NewReader(io.LimitReader(conn, 64<<10))
	response, err := http.ReadResponse(answer, request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		return nil, errors.New(response.Status)
	}
	if answer.Buffered() != 0 {
		return nil, errors.New("the proxy sent data before the relay was asked")
	}
	return conn, nil
}
