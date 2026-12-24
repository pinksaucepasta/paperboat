package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
)

// A machine that has not heard yet that access was given refuses the first streams. pb opens the stream again for a
// moment and loses nothing the SSH client sent; any other refusal, and one that lasts, is told as before.
func TestSSHStreamWaitsForAccessJustGiven(t *testing.T) {
	for name, test := range map[string]struct {
		refusals int32
		reason   string
		wait     time.Duration
		opens    int32 // 0: more than one
		want     string
	}{
		"access arrives":  {refusals: 2, reason: managedssh.RefusedNoAccess, wait: 10 * time.Second, opens: 3},
		"another refusal": {refusals: 100, reason: managedssh.RefusedNotSetUp, wait: 10 * time.Second, opens: 1, want: managedssh.RefusedNotSetUp},
		"no access":       {refusals: 100, reason: managedssh.RefusedNoAccess, wait: 600 * time.Millisecond, want: managedssh.RefusedNoAccess},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			var opens atomic.Int32
			go func() {
				for {
					conn, err := listener.Accept()
					if err != nil {
						return
					}
					refuse := opens.Add(1) <= test.refusals
					go func() {
						defer conn.Close()
						if refuse { // not closed on unread input: Windows then drops the line, which the pipe pb reads from keeps
							_ = streamauth.WriteSSHRefusal(conn, test.reason)
							_ = conn.(*net.TCPConn).CloseWrite()
							_, _ = io.Copy(io.Discard, conn)
							return
						}
						_, _ = io.WriteString(conn, "SSH-2.0-server\r\n")
						_, _ = io.Copy(conn, conn)
					}()
				}
			}()
			open := func(ctx context.Context) (io.ReadWriteCloser, error) {
				return (&net.Dialer{}).DialContext(ctx, "tcp", listener.Addr().String())
			}
			first, err := open(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			stream := awaitSSHAccess(t.Context(), test.wait, first, open)
			defer stream.Close()
			const sent = "SSH-2.0-client\r\n"
			if _, err := io.WriteString(stream, sent); err != nil {
				t.Fatal(err)
			}
			remote := bufio.NewReader(stream)
			refusal := managedssh.ReadServerStart(remote)
			if test.want != "" {
				var refused *managedssh.RefusedError
				if !errors.As(refusal, &refused) || refused.Reason != test.want {
					t.Fatalf("refusal = %v, want %s", refusal, test.want)
				}
			} else {
				got := make([]byte, len("SSH-2.0-server\r\n"+sent))
				if _, err := io.ReadFull(remote, got); refusal != nil || err != nil || string(got) != "SSH-2.0-server\r\n"+sent {
					t.Fatalf("got %q, %v, %v", got, refusal, err)
				}
			}
			if got := opens.Load(); test.opens != 0 && got != test.opens || test.opens == 0 && got < 2 {
				t.Fatalf("opened %d times", got)
			}
		})
	}
}
