package main

import (
	"bytes"
	"context"
	"net"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
)

type originCheckerFunc func(context.Context, tunnellease.LeaseTarget) error

func (f originCheckerFunc) CheckOrigin(ctx context.Context, target tunnellease.LeaseTarget) error {
	return f(ctx, target)
}

func TestTemporaryOriginDownNamesAddressAndReason(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close() // nothing listens now: the dial is refused
	target := tunnellease.LeaseTarget{Scheme: "http", Address: address}
	dial := originCheckerFunc(func(ctx context.Context, target tunnellease.LeaseTarget) error {
		connection, err := (&net.Dialer{}).DialContext(ctx, "tcp", target.Address)
		if err == nil {
			_ = connection.Close()
		}
		return err
	})
	var out bytes.Buffer
	if err := writeTemporaryOriginDown(context.Background(), &out, dial, target); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "Your app at "+address+" isn't answering (connection refused)") {
		t.Fatalf("message = %q", got)
	}
	out.Reset()
	if err := writeTemporaryOriginDown(context.Background(), &out, originCheckerFunc(func(context.Context, tunnellease.LeaseTarget) error { return nil }), target); err != nil || out.Len() != 0 {
		t.Fatalf("an app that answers again must print nothing: %q %v", out.String(), err)
	}
}
