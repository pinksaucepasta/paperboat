// Package nativesession connects direct Tailcat sessions to the existing host
// application handlers without entering the legacy carrier stack.
package nativesession

import (
	"context"
	"errors"
	"io"
	"net"
	"reflect"
	"sync"

	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
	"github.com/pinksaucepasta/paperboat/shared/quicend"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/quic-go/quic-go"
)

var ErrInvalid = errors.New("invalid native application session")

type Config struct {
	Authorize               func(context.Context, streamauth.Header) (string, error)
	ServeStream             func(context.Context, streamauth.Header, net.Conn) error
	ServeTransfer           func(context.Context, net.Conn) error
	ServeAuthorizedTransfer func(context.Context, streamauth.Header, net.Conn) error
	ServeHTTP3              func(context.Context, *native.Session, func(context.Context, streamauth.Header) (string, error)) error
	// ObserveFailure receives the original error once for each background
	// stream or transfer handler failure. Calls may be concurrent; Service
	// neither formats nor stores the error.
	ObserveFailure func(context.Context, FailureKind, error)
}

// FailureKind is the finite set of background application handlers whose
// errors Service consumes so one stream cannot stop the peer listener.
type FailureKind uint8

const (
	FailureStream FailureKind = iota + 1
	FailureTransfer
)

type Service struct {
	config  Config
	workers sync.WaitGroup
}

func New(config Config) (*Service, error) {
	if config.Authorize == nil || config.ServeStream == nil || (config.ServeTransfer == nil && config.ServeAuthorizedTransfer == nil) {
		return nil, ErrInvalid
	}
	return &Service{config: config}, nil
}

func (s *Service) Serve(ctx context.Context, session *native.Session) error {
	if ctx == nil || session == nil {
		return ErrInvalid
	}
	if session.IsPrivateHTTP3() {
		if s.config.ServeHTTP3 == nil {
			return ErrInvalid
		}
		return s.config.ServeHTTP3(ctx, session, s.config.Authorize)
	}
	ctx = native.ContextWithPeer(ctx, session)
	// Admission of each stream (credential header, server check) runs in its own goroutine, at most maximumAdmissions
	// at a time: a slow admission must not hold up the accept loop and the streams behind it.
	admitting := make(chan struct{}, maximumAdmissions)
	for {
		connection, err := session.Accept(ctx)
		if err != nil {
			return err
		}
		select {
		case admitting <- struct{}{}:
		case <-ctx.Done():
			_ = connection.Close()
			return ctx.Err()
		}
		s.workers.Add(1)
		go func() {
			defer safego.Report()
			defer s.workers.Done()
			var authorizationResource string
			admitted, header, err := session.Admit(ctx, connection, func(authorizeCtx context.Context, value streamauth.Header) (string, error) {
				var authorizeErr error
				authorizationResource, authorizeErr = s.config.Authorize(authorizeCtx, value)
				return authorizationResource, authorizeErr
			})
			<-admitting
			if err != nil {
				return // a rejected stream was refused and closed by Admit
			}
			s.serveOne(ctx, header, admitted)
		}()
	}
}

// maximumAdmissions bounds the streams of one peer session being admitted at once (a served stream no longer counts);
// QUIC's own incoming-stream credit (peerquic maxInteractiveStreams) bounds how many can wait for this.
const maximumAdmissions = 512

// Wait joins application handlers after the owning native sessions are closed.
func (s *Service) Wait() { s.workers.Wait() }

func (s *Service) serveOne(ctx context.Context, header streamauth.Header, connection net.Conn) {
	var (
		kind FailureKind
		err  error
	)
	defer func() {
		if closeErr := connection.Close(); closeErr != nil {
			if err == nil {
				err = closeErr
			} else {
				err = errors.Join(err, closeErr)
			}
		}
		if s.config.ObserveFailure != nil && !normalHandlerTermination(err) {
			s.config.ObserveFailure(ctx, kind, err)
		}
	}()
	if header.Consumer == "file_transfer" {
		kind = FailureTransfer
		if s.config.ServeAuthorizedTransfer != nil {
			err = s.config.ServeAuthorizedTransfer(ctx, header, connection)
		} else {
			err = s.config.ServeTransfer(ctx, connection)
		}
	} else {
		kind = FailureStream
		err = s.config.ServeStream(ctx, header, connection)
	}
}

func normalHandlerTermination(err error) bool {
	if err == nil {
		return true
	}
	queue := []error{err}
	visited := 0
	for len(queue) != 0 {
		if visited >= 16 {
			return false
		}
		current := queue[0]
		queue = queue[1:]
		visited++
		if current == nil {
			continue
		}
		typeOf := reflect.TypeOf(current)
		value := reflect.ValueOf(current)
		switch value.Kind() {
		case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
			if value.IsNil() {
				return false
			}
		}
		// quic-go's connection errors also unwrap to net.ErrClosed: a lost or broken connection is not a normal end.
		switch current.(type) {
		case *quic.IdleTimeoutError, *quic.StatelessResetError, *quic.TransportError, *quic.ApplicationError:
			if _, failed := quicend.Classify(current); failed {
				return false
			}
		}
		switch wrapped := current.(type) {
		case interface{ Unwrap() []error }:
			causes := wrapped.Unwrap()
			if len(causes) == 0 || len(causes) > 16-visited-len(queue) {
				return false
			}
			added := false
			for _, cause := range causes {
				if cause != nil {
					queue = append(queue, cause)
					added = true
				}
			}
			if !added {
				return false
			}
		case interface{ Unwrap() error }:
			if cause := wrapped.Unwrap(); cause != nil {
				if visited+len(queue)+1 > 16 {
					return false
				}
				queue = append(queue, cause)
				continue
			}
			if !normalHandlerLeaf(current, typeOf) {
				return false
			}
		default:
			if !normalHandlerLeaf(current, typeOf) {
				return false
			}
		}
	}
	return true
}

func normalHandlerLeaf(err error, typeOf reflect.Type) bool {
	if !typeOf.Comparable() {
		return false
	}
	return err == io.EOF || err == net.ErrClosed || err == context.Canceled || native.OrderlyStreamReset(err)
}
