package derpquic

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"time"

	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=batched-grant-auth-frames
	"tailscale.com/types/key"
)

// Commit the complete signed credential once. Publishing only its first part
// narrows the root fence and cannot authenticate a cached multipart grant on a
// new transport generation. Every part retains its signature and TLS binding.
func writeAuthRequest(w io.Writer, parts []string, namespace [32]byte, disco key.DiscoPublic) error {
	if len(parts) == 0 || len(parts) > MaxGrantParts {
		return ErrAdmission
	}
	kind, body := authFrame([]byte(parts[0]), namespace, disco)
	if namespace != ([32]byte{}) {
		binary.BigEndian.PutUint32(body[64:68], uint32(len(parts)))
	} else if len(parts) > 1 {
		kind = frameAuthBatch
		body = make([]byte, 4, 4+len(parts[0]))
		binary.BigEndian.PutUint32(body, uint32(len(parts)))
		body = append(body, parts[0]...)
	}
	if err := writeFrame(w, kind, body); err != nil {
		return err
	}
	for _, part := range parts[1:] {
		if err := writeFrame(w, frameAuth, []byte(part)); err != nil {
			return err
		}
	}
	return nil
}

// writeProcess says which process a new connection is of, before its grant; one without says nothing.
func writeProcess(w io.Writer, process Process) error {
	if process == NewestProcess {
		return nil
	}
	return writeFrame(w, frameProcess, process[:])
}

// readProcess reads p's process, when it says one, and the frame after it.
func (p *peerConn) readProcess() (kind byte, body []byte, err error) {
	kind, body, err = readFrame(p.stream)
	if err != nil || kind != frameProcess {
		return kind, body, err
	}
	if len(body) != len(p.process) || Process(body) == NewestProcess || Process(body) == AllProcesses {
		return 0, nil, ErrProtocol
	}
	p.process = Process(body)
	return readFrame(p.stream)
}

// grantAdmissionError identifies the certificate-bound subject of a refused grant.
type grantAdmissionError struct {
	error
	accountID, endpointID string
}

func (e *grantAdmissionError) Unwrap() error { return e.error }

func (s *Server) admitAuthParts(p *peerConn, body []byte, count uint32, now time.Time) error {
	p.stream.SetReadDeadline(now.Add(5 * time.Second))
	defer p.stream.SetReadDeadline(time.Time{})
	var merged Grant
	tokens := make([]string, 0, count)
	digest := sha256.New()
	var expired error
	// Parts arrive over up to the read deadline: each is verified on the clock it arrives at, and
	// every part must still be valid when the merged grant is admitted.
	earliest := int64(math.MaxInt64)
	// The injected now is the clock; parts that arrive later are judged at now plus the time waited.
	began := time.Now()
	clock := func() time.Time { return now.Add(time.Since(began)) }
	for i := uint32(0); i < count; i++ {
		if i != 0 {
			kind, next, err := readFrame(p.stream)
			if err != nil {
				return err
			}
			if kind != frameAuth {
				return ErrProtocol
			}
			body = next
			s.mu.Lock()
			account := s.accounts[merged.AccountID]
			s.mu.Unlock()
			if !p.rate.allow(time.Now(), len(body)) || account != nil && !account.allow(time.Now(), len(body)) {
				return ErrOverload
			}
		}
		tokens = append(tokens, string(body))
		grant, err := s.verify(string(body), p.state(), clock())
		if errors.Is(err, ErrExpired) {
			if expired == nil {
				expired = err
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("verify grant: %w", err)
		}
		if expired != nil {
			continue
		}
		earliest = min(earliest, grant.ExpiresAt)
		digest.Write(grant.signedHash[:])
		if i == 0 {
			merged = grant
			continue
		}
		if !sameGrantIdentity(merged, grant) {
			return fmt.Errorf("grant part identity: %w", ErrAdmission)
		}
		merged = mergeGrants(merged, grant)
	}
	now = clock()
	if expired != nil {
		return expired
	}
	if earliest <= now.Unix() {
		return fmt.Errorf("grant expired while receiving relay authorization; refresh authority: %w", ErrExpired)
	}
	if count > 1 {
		copy(merged.signedHash[:], digest.Sum(nil))
	}
	if err := s.admit(p, merged, now); err != nil {
		return &grantAdmissionError{fmt.Errorf("admit: %w", err), merged.AccountID, merged.EndpointID}
	}
	s.rememberTokens(p, merged, tokens)
	return nil
}
