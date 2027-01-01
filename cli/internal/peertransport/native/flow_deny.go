package native

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
	"github.com/pinksaucepasta/paperboat/shared/nativeflow"
	"github.com/pinksaucepasta/paperboat/shared/peerconsumer"
)

// DeniedStream is one refused incoming stream for the host's flow log (shared/nativeflow): the session's verified
// peer, the consumer ("unknown" when the header named none this host serves), the target only when it decoded as a
// valid binding or login user, and a nativeflow denied reason.
type DeniedStream struct {
	PeerAccountID, PeerEndpointID, Consumer, Target, Reason string
	Carriage                                                *tailnet.PeerCarriage // what carried the refused request
}

// Flow-log reasons a host decides (shared/nativeflow Flow.Reason).
const (
	DenyHeaderInvalid   = "header_invalid"
	DenyDeadlinePassed  = "deadline_passed"
	DenyCredential      = "credential"
	DenyScope           = "scope"
	DenyUnavailable     = "unavailable"
	DenyLoginNotAllowed = "login_not_allowed"
	DenyRevoked         = "revoked"
)

// Deny records a refused stream of this session with what its header proved (a zero header when it did not parse).
// health_probe opens no stream and is never logged.
func (s *Session) Deny(header streamauth.Header, reason string) {
	if s == nil || s.owner == nil || s.owner.denyIncoming == nil || reason == "" || header.Consumer == peerconsumer.HealthProbe {
		return
	}
	consumer := header.Consumer
	if peerconsumer.NetworkCapability(consumer) == "" {
		consumer = "unknown"
	}
	target, exit := flowTarget(header)
	if exit {
		consumer = nativeflow.ExitNode
	}
	s.owner.denyIncoming(DeniedStream{PeerAccountID: s.binding.AccountID, PeerEndpointID: s.binding.EndpointID, Consumer: consumer, Target: target, Reason: reason, Carriage: s.owner.authority.PeerCarriage(s.peerID)})
}

// headerDenial is the reason for a header that could not be read or parsed.
func headerDenial(err error) string {
	if errors.Is(err, streamauth.ErrExpired) {
		return DenyDeadlinePassed
	}
	return DenyHeaderInvalid
}

// flowTarget is what the flow log says a stream reached: the machine's port or a LAN target's host:port for
// private streams, the login user for ssh, and only when it decoded as a valid binding for that consumer (Validate
// already checked the login user): a refused peer's free-form target never reaches the log. exit is a stream through
// this machine as an exit node, whose destination is never logged.
func flowTarget(header streamauth.Header) (target string, exit bool) {
	switch header.Consumer {
	case peerconsumer.SSH:
		return header.LoginUser, false
	case peerconsumer.PrivateTCP, peerconsumer.PrivateUDP:
		binding, err := nativeprivate.Decode([]byte(header.Target), time.Time{}) // shape only: an expired binding still names its target
		if err != nil || header.Consumer != "private_"+binding.Protocol {
			return "", false
		}
		switch {
		case binding.ResourceKind == nativeprivate.KindExit:
			return "", true
		case nativeprivate.LAN(binding.ResourceKind):
			return binding.TargetAddress, false
		}
		_, port, _ := net.SplitHostPort(binding.TargetAddress)
		return port, false
	}
	return "", false
}

// credentialWorkspace is the workspace a stream's credential names, "" when it has none. It is read only for a
// stream the host admitted, so the credential was verified.
func credentialWorkspace(credential string) string {
	var claims struct {
		WorkspaceID string `json:"workspace_id"`
	}
	parts := strings.Split(credential, ".")
	if len(parts) != 3 {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || json.Unmarshal(raw, &claims) != nil {
		return ""
	}
	return claims.WorkspaceID
}
