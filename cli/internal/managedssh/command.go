package managedssh

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net"
	"strings"
	"time"
	"unicode"

	"github.com/pinksaucepasta/paperboat/shared/safego"
	"golang.org/x/crypto/ssh"
)

var (
	ErrSSHCommandInvalid  = errors.New("managed SSH command request is invalid")
	ErrSSHCommandShutdown = errors.New("managed SSH command did not shut down")
)

const sshCommandShutdownTimeout = 5 * time.Second

// SSHCommandConfig contains the already-authorized inputs for one SSH exec
// request. Input, when non-nil, must be an owned reader whose Close unblocks
// Read. RunSSHCommand closes it on every return path.
type SSHCommandConfig struct {
	Address            string
	User               string
	Command            string
	Signer             ssh.Signer
	AuthorizedHostKeys []string
	Input              io.ReadCloser
	Output             io.Writer
	ErrorOutput        io.Writer
}

type sshCommandHandshake struct {
	connection ssh.Conn
	channels   <-chan ssh.NewChannel
	requests   <-chan *ssh.Request
	err        error
}

// RunSSHCommand opens exactly one pinned SSH connection over stream and runs
// one remote command. It never retries or falls back after the handshake
// starts. Remote *ssh.ExitError values are returned unchanged.
func RunSSHCommand(ctx context.Context, stream io.ReadWriteCloser, config SSHCommandConfig) error {
	if ctx == nil || stream == nil || config.Address == "" || config.User == "" ||
		config.Command == "" || len(config.Command) > 1<<20 ||
		strings.ContainsRune(config.Address, 0) || strings.ContainsRune(config.Command, 0) ||
		ValidateUsername(config.User) != nil || config.Signer == nil ||
		config.Output == nil || config.ErrorOutput == nil {
		closeSSHCommandInput(config.Input)
		if stream != nil {
			_ = stream.Close()
		}
		return ErrSSHCommandInvalid
	}
	keys, err := ParseHostPublicKeys(config.AuthorizedHostKeys)
	if err != nil {
		closeSSHCommandInput(config.Input)
		_ = stream.Close()
		return errors.Join(ErrSSHCommandInvalid, err)
	}
	allowed := make(map[[32]byte]string, len(keys))
	for _, key := range keys {
		allowed[key.Fingerprint] = key.Algorithm
	}
	// Set once the host proved its key: what fails after it is the login, not the connection.
	hostProved, bannerShown := false, false
	clientConfig := &ssh.ClientConfig{
		User:              config.User,
		Auth:              []ssh.AuthMethod{ssh.PublicKeys(config.Signer)},
		HostKeyAlgorithms: openSSHHostKeyAlgorithms(keys),
		HostKeyCallback: func(_ string, _ net.Addr, actual ssh.PublicKey) error {
			if actual == nil {
				return ErrKnownHosts
			}
			algorithm, ok := allowed[sha256.Sum256(actual.Marshal())]
			if !ok || algorithm != actual.Type() {
				return ErrKnownHosts
			}
			hostProved = true
			return nil
		},
		// Why a login is refused (an expired account, a machine that is shutting down) comes as a banner, which ssh prints too.
		BannerCallback: func(message string) error {
			bannerShown = true
			if config.ErrorOutput != nil {
				_, _ = io.WriteString(config.ErrorOutput, printableBanner(message))
			}
			return nil
		},
	}
	handshakeDone := make(chan sshCommandHandshake, 1)
	go func() {
		// The host answers first: its refusal line, sshd's banner, or nothing at all when it ended the stream.
		reader := bufio.NewReader(stream)
		if startErr := ReadServerStart(reader); startErr != nil {
			handshakeDone <- sshCommandHandshake{err: startErr}
			return
		}
		connection, channels, requests, handshakeErr := ssh.NewClientConn(sshProbeConn{ReadWriteCloser: startedStream{ReadWriteCloser: stream, reader: reader}}, config.Address, clientConfig)
		handshakeDone <- sshCommandHandshake{connection: connection, channels: channels, requests: requests, err: handshakeErr}
	}()
	var handshake sshCommandHandshake
	select {
	case handshake = <-handshakeDone:
	case <-ctx.Done():
		closeSSHCommandInput(config.Input)
		_ = stream.Close()
		if !waitSSHCommandHandshake(handshakeDone) {
			return errors.Join(managedSSHContextError(ctx), ErrSSHCommandShutdown)
		}
		return managedSSHContextError(ctx)
	}
	if handshake.err != nil {
		closeSSHCommandInput(config.Input)
		_ = stream.Close()
		// A connection that only broke is no refusal, but sshd itself hangs up after a banner that says why.
		if hostProved && (bannerShown || !connectionBroke(handshake.err)) {
			return &RefusedError{Reason: RefusedLogin}
		}
		return handshake.err
	}
	client := ssh.NewClient(handshake.connection, handshake.channels, handshake.requests)
	defer closeSSHCommandTransport(client, stream)
	session, err := client.NewSession()
	if err != nil {
		closeSSHCommandInput(config.Input)
		return err
	}
	session.Stdout = config.Output
	session.Stderr = config.ErrorOutput

	var (
		inputDone <-chan error
	)
	if config.Input != nil {
		inputPipe, pipeErr := session.StdinPipe()
		if pipeErr != nil {
			closeSSHCommandInput(config.Input)
			_ = session.Close()
			return pipeErr
		}
		done := make(chan error, 1)
		inputDone = done
		go func() {
			defer safego.Report()
			_, copyErr := io.Copy(inputPipe, config.Input)
			closeErr := inputPipe.Close()
			done <- errors.Join(copyErr, closeErr)
		}()
	}

	runDone := make(chan error, 1)
	go func() { runDone <- session.Run(config.Command) }()
	var runErr error
	select {
	case runErr = <-runDone:
	case <-ctx.Done():
		closeSSHCommandInput(config.Input)
		_ = stream.Close()
		_ = session.Close()
		if !waitSSHCommandRun(runDone) || !waitSSHCommandInput(inputDone) {
			return errors.Join(managedSSHContextError(ctx), ErrSSHCommandShutdown)
		}
		return managedSSHContextError(ctx)
	}
	closeSSHCommandInput(config.Input)
	_ = session.Close()
	if !waitSSHCommandInput(inputDone) {
		return errors.Join(runErr, ErrSSHCommandShutdown)
	}
	return runErr
}

func closeSSHCommandInput(input io.ReadCloser) {
	if input != nil {
		_ = input.Close()
	}
}

func closeSSHCommandTransport(client *ssh.Client, stream io.Closer) {
	// Closing the underlying peer stream first makes ssh.Client.Close bounded
	// even when the remote has stopped reading SSH disconnect messages.
	_ = stream.Close()
	_ = client.Close()
}

func waitSSHCommandHandshake(done <-chan sshCommandHandshake) bool {
	timer := time.NewTimer(sshCommandShutdownTimeout)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

func waitSSHCommandRun(done <-chan error) bool {
	timer := time.NewTimer(sshCommandShutdownTimeout)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

func waitSSHCommandInput(done <-chan error) bool {
	if done == nil {
		return true
	}
	timer := time.NewTimer(sshCommandShutdownTimeout)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

func connectionBroke(err error) bool {
	var network net.Error
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.ErrClosedPipe) || errors.Is(err, net.ErrClosed) || errors.As(err, &network)
}

// printableBanner is the server's text without the control characters that could rewrite the terminal.
func printableBanner(message string) string {
	clean := strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			return -1
		}
		return r
	}, message)
	if clean == "" || strings.HasSuffix(clean, "\n") {
		return clean
	}
	return clean + "\n"
}
