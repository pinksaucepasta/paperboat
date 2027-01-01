package localapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

// LANBroker is the daemon's LAN route table (lanroute.Router): what the one PAC sends through the proxy,
// and one authorized stream to a published LAN host or exit-node destination.
type LANBroker interface {
	LANRoutes(context.Context) (lanroute.Routes, error)
	OpenLAN(context.Context, string, uint16) (net.Conn, error)
}

// LANStreamRequest names the destination of one LAN stream: a published LAN host's name or (exit node) any host.
type LANStreamRequest struct {
	Host string `json:"host"`
	Port uint16 `json:"port"`
}

const (
	lanRoutesPath  = "/v1/lan-routes"
	lanStreamsPath = "/v1/lan-streams"
	// lanOpenLimit bounds one stream open: grant issue, peer session and the remote machine's dial.
	lanOpenLimit = 30 * time.Second
	// exitNodeHeader names the exit node a stream goes through (lanroute.Routes.ExitNode).
	exitNodeHeader = "X-Paperboat-Exit-Node"
)

// Error codes a LAN request answers with, besides lanRefusals.
const (
	lanCodeUnavailable  = "lan_unavailable"
	lanCodeStreamFailed = "lan_stream_unavailable"
)

// lanRefusals are the codes lanroute's refusals travel as, both ways.
var lanRefusals = []struct {
	code   string
	status int
	err    error
}{
	{"lan_exit_off", http.StatusForbidden, lanroute.ErrExitOff},
	{"lan_not_routed", http.StatusForbidden, lanroute.ErrNotRouted},
	{"lan_not_published", http.StatusForbidden, lanroute.ErrNotPublished},
	{"lan_blocked", http.StatusForbidden, lanroute.ErrBlocked},
	{"lan_sign_in_due", http.StatusForbidden, lanroute.ErrSignInDue},
	{"lan_no_access", http.StatusForbidden, lanroute.ErrNoAccess},
	{"lan_machine_offline", http.StatusBadGateway, lanroute.ErrOffline},
	{"lan_elsewhere", http.StatusBadGateway, lanroute.ErrElsewhere},
	{"lan_two_networks", http.StatusBadGateway, lanroute.ErrTwoNetworks},
	{"lan_port_closed", http.StatusBadGateway, lanroute.ErrPortClosed},
	{"lan_not_answering", http.StatusBadGateway, lanroute.ErrNotAnswering},
}

func (s *Server) lanRoutes(writer http.ResponseWriter, request *http.Request, requestID string) {
	if request.Method != http.MethodGet {
		writer.Header().Set("Allow", http.MethodGet)
		writeError(writer, http.StatusMethodNotAllowed, requestID, "method_not_allowed", "LAN routes method not allowed")
		return
	}
	if request.URL.RawQuery != "" || request.ContentLength != 0 || request.Header.Get("Content-Type") != "" {
		writeError(writer, http.StatusBadRequest, requestID, "invalid_request", "LAN routes request is invalid")
		return
	}
	routes := lanroute.Routes{}
	if s.config.LAN != nil {
		var err error
		if routes, err = s.config.LAN.LANRoutes(request.Context()); err != nil {
			writeError(writer, http.StatusServiceUnavailable, requestID, lanCodeUnavailable, "LAN routes are unavailable; run pb doctor")
			return
		}
	}
	encoded, err := json.Marshal(routes)
	if err != nil || len(encoded) > maxJSONBytes {
		writeError(writer, http.StatusServiceUnavailable, requestID, lanCodeUnavailable, "LAN routes are too large to send")
		return
	}
	writer.Header().Set("Content-Type", "application/json")
	writer.Header().Set("X-Paperboat-Protocol", ProtocolV1)
	_, _ = writer.Write(encoded)
}

func (s *Server) lanStream(writer http.ResponseWriter, request *http.Request, requestID string, peer Peer) {
	if request.Method != http.MethodPost || request.URL.RawQuery != "" || request.Header.Get("Content-Type") != "application/json" || request.ContentLength < 0 || request.ContentLength > maxJSONBytes {
		writeError(writer, http.StatusBadRequest, requestID, "invalid_request", "LAN stream request is invalid")
		return
	}
	var value LANStreamRequest
	if err := decodeStrictJSON(io.LimitReader(request.Body, maxJSONBytes+1), &value); err != nil || value.Host == "" || len(value.Host) > 255 || value.Port == 0 {
		writeError(writer, http.StatusBadRequest, requestID, "invalid_request", "LAN stream request is invalid")
		return
	}
	if s.config.LAN == nil {
		writeError(writer, http.StatusServiceUnavailable, requestID, lanCodeUnavailable, lanroute.ErrUnavailable.Error())
		return
	}
	opening, cancel := context.WithTimeout(request.Context(), lanOpenLimit)
	stream, err := s.config.LAN.OpenLAN(opening, value.Host, value.Port)
	cancel()
	if err != nil || stream == nil {
		if stream != nil {
			_ = stream.Close()
		}
		if refusal := (*lanroute.Refusal)(nil); errors.As(err, &refusal) && safeText(refusal.Message) {
			for _, known := range lanRefusals {
				if refusal.Err == known.err {
					writeError(writer, known.status, requestID, known.code, refusal.Message)
					return
				}
			}
		}
		switch {
		case errors.Is(err, lanroute.ErrUnavailable):
			writeError(writer, http.StatusServiceUnavailable, requestID, lanCodeUnavailable, lanroute.ErrUnavailable.Error())
		default:
			if err == nil {
				err = ErrInvalidResponse
			}
			s.recordCause(request.Context(), "lan_stream", err)
			if writeServerRefusal(writer, requestID, err) || writeCredentialExpired(writer, requestID, err) {
				return
			}
			errorreport.Current().ObserveFailure(request.Context(), "paperboatd", "lan_access", "stream_open", "lan_stream_failed", err)
			writeError(writer, http.StatusServiceUnavailable, requestID, lanCodeStreamFailed, "the LAN stream could not open; check the publishing machine is online with pb doctor")
		}
		return
	}
	hijacker, ok := writer.(http.Hijacker)
	if !ok {
		_ = stream.Close()
		writeError(writer, http.StatusInternalServerError, requestID, "upgrade_unavailable", "local stream upgrade is unavailable")
		return
	}
	local, buffered, err := hijacker.Hijack()
	if err != nil {
		_ = stream.Close()
		return
	}
	if err := local.SetDeadline(time.Time{}); err != nil {
		_ = local.Close()
		_ = stream.Close()
		return
	}
	exit := ""
	if through, ok := stream.(interface{ ExitNode() string }); ok && safeText(through.ExitNode()) {
		exit = exitNodeHeader + ": " + through.ExitNode() + "\r\n"
	}
	if _, err = buffered.WriteString("HTTP/1.1 200 OK\r\nX-Paperboat-Protocol: " + ProtocolV1 + "\r\n" + exit + "Connection: close\r\n\r\n"); err != nil || buffered.Flush() != nil {
		_ = local.Close()
		_ = stream.Close()
		return
	}
	streamCtx, cancelStream := context.WithCancel(context.WithoutCancel(request.Context()))
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		watchPeerHangup(streamCtx, local, peer, cancelStream)
	}()
	go func() {
		defer safego.Report()
		bridgePeerStream(streamCtx, local, stream)
		cancelStream()
		<-watchDone
	}()
}

// LANRoutes reads the daemon's LAN route table (for the PAC).
func (c *Client) LANRoutes(ctx context.Context) (lanroute.Routes, error) {
	var routes lanroute.Routes
	if err := c.getJSON(ctx, lanRoutesPath, &routes); err != nil {
		return lanroute.Routes{}, lanRemoteError(err)
	}
	return routes, nil
}

// OpenLAN asks the daemon for one authorized stream to host:port through the route that holds it (a published
// LAN host or the selected exit node). Refusals come back as lanroute's errors.
func (c *Client) OpenLAN(ctx context.Context, host string, port uint16) (net.Conn, error) {
	if c == nil || ctx == nil || host == "" || port == 0 {
		return nil, ErrInvalidConfig
	}
	body, err := json.Marshal(LANStreamRequest{Host: host, Port: port})
	if err != nil || len(body) > maxJSONBytes {
		return nil, ErrInvalidConfig
	}
	connection, err := c.dial(ctx)
	if err != nil {
		return nil, localDialFailure(err)
	}
	stopWatching := watchStreamSetup(ctx, connection)
	defer stopWatching()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://paperboat.local"+lanStreamsPath, bytes.NewReader(body))
	if err != nil {
		_ = connection.Close()
		return nil, streamSetupFailure(ctx, err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Content-Length", strconv.Itoa(len(body)))
	request.Header.Set("X-Paperboat-Request-ID", localRequestID())
	if reference := supportref.FromContext(ctx); reference != "" {
		request.Header.Set(supportref.Header, reference)
	}
	request.Header.Set("Connection", "close")
	if err := request.Write(connection); err != nil {
		_ = connection.Close()
		return nil, streamSetupFailure(ctx, err)
	}
	response, err := http.ReadResponse(bufio.NewReader(connection), request)
	if err != nil {
		_ = connection.Close()
		return nil, streamSetupFailure(ctx, err)
	}
	if response.StatusCode != http.StatusOK || response.Header.Get("X-Paperboat-Protocol") != ProtocolV1 {
		defer response.Body.Close()
		_ = connection.Close()
		if response.StatusCode != http.StatusOK {
			return nil, lanRemoteError(decodeRemoteError(response))
		}
		return nil, ErrVersionMismatch
	}
	return &peerStreamConn{Conn: connection, reader: response.Body, exitNode: response.Header.Get(exitNodeHeader)}, nil
}

// lanRemoteError joins the daemon's refusal code back onto lanroute's error so callers branch with errors.Is.
func lanRemoteError(err error) error {
	var remote *RemoteError
	if !errors.As(err, &remote) {
		return err
	}
	for _, known := range lanRefusals {
		if remote.Code == known.code {
			return &lanroute.Refusal{Err: known.err, Message: remote.Message}
		}
	}
	if remote.Code == lanCodeUnavailable {
		return errors.Join(lanroute.ErrUnavailable, err)
	}
	return err
}
