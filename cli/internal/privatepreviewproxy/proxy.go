package privatepreviewproxy

import (
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

var ErrInvalid = errors.New("invalid private preview proxy configuration")

type Dial func(context.Context) (io.ReadWriteCloser, error)

type Config struct {
	ListenPort         uint16
	ListenAddress      string
	Dial               Dial
	MaximumConnections int
	gate               *peerGate // tests inject a fake owner lookup
	// Failed, when set, receives the support reference of each forwarded connection that failed.
	Failed func(reference string)
}

type Proxy struct {
	URL      string
	listener net.Listener
	dial     Dial
	permits  chan struct{}
	cancel   context.CancelFunc
	done     chan error
	gate     *peerGate
	failed   func(string)
	mu       sync.Mutex
	active   map[io.Closer]struct{}
	once     sync.Once
}

// ListenNetwork is the network ("tcp4" or "tcp6") a listener on host uses, for a literal IP address only: loopback by
// default, or another address (0.0.0.0, ::, a LAN address) the user chose with --listen, like ssh -L's bind address.
func ListenNetwork(host string) (string, bool) {
	ip := net.ParseIP(host)
	if ip == nil || strings.Contains(host, "%") {
		return "", false
	}
	if ip.To4() != nil && !strings.Contains(host, ":") {
		return "tcp4", true
	}
	return "tcp6", true
}

// IsLoopbackListen reports whether a host:port listens on loopback only.
func IsLoopbackListen(address string) bool {
	host, _, err := net.SplitHostPort(address)
	ip := net.ParseIP(host)
	return err == nil && ip != nil && ip.IsLoopback()
}

func Start(ctx context.Context, config Config) (*Proxy, error) {
	if config.MaximumConnections == 0 {
		config.MaximumConnections = 128
	}
	if ctx == nil || config.Dial == nil || config.MaximumConnections < 1 || config.MaximumConnections > 4096 {
		return nil, ErrInvalid
	}
	// Prove the selected peer path and remote loopback target before exposing a
	// listener, but never reuse this authorization for a later local connection.
	preflight, err := config.Dial(ctx)
	if err != nil {
		return nil, err
	}
	if err := preflight.Close(); err != nil {
		return nil, err
	}
	listenAddress := net.JoinHostPort("127.0.0.1", strconv.Itoa(int(config.ListenPort)))
	listenNetwork := "tcp4"
	if config.ListenAddress != "" {
		host, port, splitErr := net.SplitHostPort(strings.TrimSpace(config.ListenAddress))
		parsedPort, portErr := strconv.ParseUint(port, 10, 16)
		network, ok := ListenNetwork(host)
		if splitErr != nil || portErr != nil || strconv.FormatUint(parsedPort, 10) != port || !ok {
			return nil, ErrInvalid
		}
		listenAddress, listenNetwork = net.JoinHostPort(host, port), network

	}
	gate := config.gate
	if gate == nil {
		gate = newPeerGate()
	}
	listener, err := net.Listen(listenNetwork, listenAddress)
	if err != nil {
		return nil, err
	}
	runCtx, cancel := context.WithCancel(ctx)
	proxy := &Proxy{URL: "http://" + listener.Addr().String(), listener: listener, dial: config.Dial, permits: make(chan struct{}, config.MaximumConnections), cancel: cancel, done: make(chan error, 1), active: make(map[io.Closer]struct{}), gate: gate, failed: config.Failed}
	go proxy.run(runCtx)
	go func() {
		<-runCtx.Done()
		_ = proxy.Close()
	}()
	return proxy, nil
}

func (p *Proxy) Wait() error {
	if p == nil || p.done == nil {
		return ErrInvalid
	}
	return <-p.done
}

func (p *Proxy) Close() error {
	if p == nil {
		return nil
	}
	var result error
	p.once.Do(func() {
		p.cancel()
		result = p.listener.Close()
		p.mu.Lock()
		active := make([]io.Closer, 0, len(p.active))
		for connection := range p.active {
			active = append(active, connection)
		}
		p.mu.Unlock()
		for _, connection := range active {
			result = errors.Join(result, connection.Close())
		}
	})
	return result
}

func (p *Proxy) run(ctx context.Context) {
	defer safego.Report()
	var workers sync.WaitGroup
	var result error
	defer func() {
		_ = p.Close()
		workers.Wait()
		if result == nil {
			result = contextCause(ctx)
		}
		p.done <- result
		close(p.done)
	}()
	for {
		local, err := p.listener.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			result = err
			return
		}
		if !p.gate.allow(local) {
			_ = local.Close() // before any stream is opened for another user
			continue
		}
		select {
		case p.permits <- struct{}{}:
		case <-ctx.Done():
			_ = local.Close()
			return
		}
		remote, err := p.dial(ctx)
		if err != nil {
			if ctx.Err() == nil {
				p.report(errorreport.Current().CaptureFailure(ctx, "pb", "connect", "peer_connect", errorreport.PrivateAccessCode("dial", err), err))
			}
			_ = local.Close()
			<-p.permits
			continue
		}
		p.track(local, true)
		p.track(remote, true)
		workers.Add(1)
		go func() {
			defer safego.Report()
			defer workers.Done()
			defer func() { <-p.permits }()
			if err := copyBoth(local, remote); err != nil && ctx.Err() == nil && !errors.Is(err, net.ErrClosed) {
				p.report(errorreport.Current().CaptureFailure(ctx, "pb", "connect", "delivery", errorreport.PrivateAccessCode("copy", err), err))
			}
			p.track(local, false)
			p.track(remote, false)
			_ = local.Close()
			_ = remote.Close()
		}()
	}
}

func (p *Proxy) report(fault errorreport.Fault) {
	if p.failed != nil && fault.SupportReference != "" {
		p.failed(fault.SupportReference)
	}
}

func (p *Proxy) track(connection io.Closer, add bool) {
	p.mu.Lock()
	if add {
		p.active[connection] = struct{}{}
	} else {
		delete(p.active, connection)
	}
	p.mu.Unlock()
}

func copyBoth(local net.Conn, remote io.ReadWriteCloser) error {
	results := make(chan error, 2)
	go func() {
		defer safego.Report()
		_, err := io.Copy(remote, local)
		if closer, ok := remote.(interface{ CloseWrite() error }); ok {
			err = errors.Join(err, closer.CloseWrite())
		} else {
			err = errors.Join(err, remote.Close())
		}
		results <- err
	}()
	go func() {
		defer safego.Report()
		_, err := io.Copy(local, remote)
		if closer, ok := local.(interface{ CloseWrite() error }); ok {
			err = errors.Join(err, closer.CloseWrite())
		} else {
			err = errors.Join(err, local.Close())
		}
		results <- err
	}()
	return errors.Join(<-results, <-results)
}

func contextCause(ctx context.Context) error {
	err := context.Cause(ctx)
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return nil
	}
	return err
}
