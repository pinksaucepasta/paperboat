//go:build windows

package machineguard

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Microsoft/go-winio"

	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
)

type Client struct {
	// claims records whether the guard answered status with FeatureAddressClaims.
	claims atomic.Bool
	mu     sync.Mutex
	conn   net.Conn
}

func Connect(ctx context.Context, path string) (*Client, error) {
	if path == "" {
		path = DefaultSocket()
	}
	conn, err := winio.DialPipeAccessImpLevel(ctx, path, pipeClientAccess, winio.PipeImpLevelImpersonation)
	if err != nil {
		return nil, err
	}
	if err = verifySystemPipe(conn); err != nil {
		return nil, errors.Join(err, conn.Close())
	}
	if err = writePipePreface(ctx, conn); err != nil {
		return nil, errors.Join(err, conn.Close())
	}
	return &Client{conn: conn}, nil
}

func writePipePreface(ctx context.Context, conn net.Conn) error {
	deadline := time.Now().Add(pipeHandshakeTimeout)
	if value, ok := ctx.Deadline(); ok && value.Before(deadline) {
		deadline = value
	}
	if err := conn.SetWriteDeadline(deadline); err != nil {
		return err
	}
	written, err := conn.Write(pipeClientPreface)
	if err == nil && written != len(pipeClientPreface) {
		err = io.ErrShortWrite
	}
	clearErr := conn.SetWriteDeadline(time.Time{})
	return errors.Join(err, clearErr)
}
func (c *Client) exchange(ctx context.Context, in request) (response, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn == nil {
		return response{}, net.ErrClosed
	}
	if err := ctx.Err(); err != nil { // ended while it waited for the request before it: nothing was sent, the connection stays good
		return response{}, err
	}
	deadline := time.Now().Add(exchangeTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if err := c.conn.SetDeadline(deadline); err != nil {
		return response{}, err
	}
	conn := c.conn
	callbackDone := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()); close(callbackDone) })
	defer func() {
		if !stop() {
			<-callbackDone
		}
		if c.conn != nil {
			_ = c.conn.SetDeadline(time.Time{})
		}
	}()
	if err := writeFrame(c.conn, in); errors.Is(err, errFrameSize) {
		return response{}, err // nothing was written
	} else if err != nil {
		err = errors.Join(err, c.conn.Close())
		c.conn = nil
		return response{}, err
	}
	var out response
	if err := readFrame(c.conn, &out); err != nil {
		err = errors.Join(err, c.conn.Close())
		c.conn = nil
		return out, err
	}
	if responseErr := responseError(out); responseErr != nil {
		return out, responseErr
	}
	return out, nil
}
func (c *Client) Acquire(ctx context.Context, hostname string, ip netip.Addr, port int) (net.Listener, error) {
	// The gateway is one listener for every OS user; the guard hands this user's connections to this listener.
	in := request{Operation: "acquire", Hostname: hostname, IP: ip.String(), Port: port, Handoff: hostname == splitdns.BrowserGatewayHostname}
	listener, _, err := c.acquire(ctx, in)
	return listener, err
}

// AcquireMachine opens a listener for one machine of one account at the address the guard assigns.
func (c *Client) AcquireMachine(ctx context.Context, account, machine, hostname string, preferred netip.Addr, port int) (net.Listener, netip.Addr, error) {
	in := request{Operation: "acquire", Hostname: hostname, IP: preferred.String(), Port: port}
	if c.claims.Load() {
		in.Account, in.Machine = account, machine
	}
	return c.acquire(ctx, in)
}

// ApplyPolicy installs the access policy of every listener acquired since the last apply in one guard
// transaction; until then their addresses stay denied.
func (c *Client) ApplyPolicy(ctx context.Context) error {
	_, err := c.exchange(ctx, request{Operation: "apply"})
	return err
}

// ReleaseMachines withdraws this connection's listeners in one guard policy change.
func (c *Client) ReleaseMachines(ctx context.Context, listeners []netip.AddrPort) error {
	in := request{Operation: "release_all"}
	for _, listener := range listeners {
		in.Listeners = append(in.Listeners, listener.String())
	}
	_, err := c.exchange(ctx, in)
	return err
}

// ReplaceClaims sends the complete machine set of account from a verified configuration.
func (c *Client) ReplaceClaims(ctx context.Context, account string, machines []string) error {
	if !c.claims.Load() {
		return nil // an older guard keeps no claims to release
	}
	_, err := c.exchange(ctx, request{Operation: "claims", Account: account, Machines: machines})
	return err
}

// AcquireService opens a listener for one published LAN service of one account (FeatureServices); the guard assigns
// the address from its service claims (the preferred server address when free on this host). Port 0 asks for one
// listener per port.
func (c *Client) AcquireService(ctx context.Context, account, service, hostname string, preferred netip.Addr, port int) (net.Listener, netip.Addr, error) {
	return c.acquire(ctx, request{Operation: "acquire", Hostname: hostname, IP: preferred.String(), Port: port, Account: account, Service: service})
}

// ReplaceServiceClaims sends the complete service set of account; the guard releases the rest into its hold.
func (c *Client) ReplaceServiceClaims(ctx context.Context, account string, services []string) error {
	_, err := c.exchange(ctx, request{Operation: "service_claims", Account: account, Services: services})
	return err
}

func (c *Client) acquire(ctx context.Context, in request) (net.Listener, netip.Addr, error) {
	out, err := c.exchange(ctx, in)
	if err != nil {
		return nil, netip.Addr{}, err
	}
	if len(out.Socket) == 0 {
		return nil, netip.Addr{}, errors.New("machine guard returned no listener")
	}
	ip := netip.MustParseAddr(in.IP)
	if out.IP != "" {
		assigned, parseErr := netip.ParseAddr(out.IP)
		if parseErr != nil {
			return nil, netip.Addr{}, errors.New("machine guard returned an invalid address")
		}
		ip = assigned
	}
	proxy := &windowsProxyListener{path: string(out.Socket), done: make(chan struct{})}
	return &windowsOwnedListener{windowsProxyListener: proxy, client: c, ip: ip.String(), port: in.Port}, ip, nil
}
func (c *Client) ReplaceAliases(ctx context.Context, aliases map[string]string) error {
	_, err := c.exchange(ctx, request{Operation: "aliases", Names: aliases})
	return err
}
func (c *Client) ReplaceNames(ctx context.Context, names map[string]netip.Addr) error {
	values := make(map[string]string, len(names))
	for name, ip := range names {
		values[name] = ip.String()
	}
	_, err := c.exchange(ctx, request{Operation: "names", Names: values})
	return err
}
func (c *Client) Status(ctx context.Context) (RuntimeStatus, error) {
	out, err := c.exchange(ctx, request{Operation: "status"})
	if err != nil {
		return RuntimeStatus{}, err
	}
	if out.Status == nil || !out.Status.Ready {
		return RuntimeStatus{}, errors.New("machine guard returned no ready status")
	}
	c.claims.Store(slices.Contains(out.Status.Features, FeatureAddressClaims))
	return *out.Status, nil
}
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn == nil {
		return nil
	}
	err := c.conn.Close()
	c.conn = nil
	return err
}

type windowsOwnedListener struct {
	*windowsProxyListener
	client *Client
	ip     string
	port   int
	once   sync.Once
	err    error
}

func (l *windowsOwnedListener) Close() error {
	l.once.Do(func() {
		_, releaseErr := l.client.exchange(context.Background(), request{Operation: "release", IP: l.ip, Port: l.port})
		l.err = errors.Join(releaseErr, l.windowsProxyListener.Close())
	})
	return l.err
}

func (c *Client) Certificate(ctx context.Context, hostname string) (CertificateBundle, error) {
	out, err := c.exchange(ctx, request{Operation: "certificate", Hostname: hostname})
	if err != nil {
		return CertificateBundle{}, err
	}
	if out.Certificate == nil {
		return CertificateBundle{}, errors.New("machine guard returned no browser certificate")
	}
	return *out.Certificate, nil
}
