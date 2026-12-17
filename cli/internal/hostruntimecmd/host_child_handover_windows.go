//go:build windows

package hostruntimecmd

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	hostruntime "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtime"
)

// windowsHandoverFile, in hostd's protected state directory (SYSTEM, Administrators and the login user only), names
// the handover pipe the serving generation answers and its token. Each run's pipe names are random, so no other
// account can create the name first, and the next host child learns it here, as the old installer passed the previous
// generation's pipe in the install config (HandoverFrom, 5de27f71b6).
const windowsHandoverFile = "handover"

// readWindowsHandover returns the serving generation's handover pipe and token.
func readWindowsHandover(stateDir string) (string, []byte, error) {
	file, err := os.Open(filepath.Join(stateDir, windowsHandoverFile))
	if err != nil {
		return "", nil, err
	}
	data, err := io.ReadAll(io.LimitReader(file, 1024))
	_ = file.Close()
	if err != nil {
		return "", nil, err
	}
	pipe, tokenText, ok := strings.Cut(strings.TrimSuffix(string(data), "\n"), "\n")
	token, decodeErr := hex.DecodeString(tokenText)
	if !ok || decodeErr != nil || len(token) != 32 || !validWindowsPipe(pipe) || !strings.HasPrefix(pipe, `\\.\pipe\paperboat-hostd-`) {
		return "", nil, errors.New("hostd's handover record is damaged")
	}
	return pipe, token, nil
}

// writeWindowsHandover records the handover pipe this generation serves now, with a fresh token.
func writeWindowsHandover(stateDir, pipe string) ([]byte, error) {
	token := make([]byte, 32)
	if _, err := rand.Read(token); err != nil {
		return nil, err
	}
	record := []byte(pipe + "\n" + hex.EncodeToString(token) + "\n")
	if err := atomicfile.Write(filepath.Join(stateDir, windowsHandoverFile), record, atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1}); err != nil {
		return nil, runtimeFailure("hostd could not record its handover pipe", err)
	}
	return token, nil
}

// watchWindowsSuccessor calls gone once the generation that took over from this one (own is this one's handover pipe)
// no longer serves its handover pipe: paperboatd stopped it on purpose, and a draining generation it cannot see must
// not keep serving or holding files.
func watchWindowsSuccessor(ctx context.Context, stateDir, own string, gone func()) {
	ticker := time.NewTicker(successorPoll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		pipe, _, err := readWindowsHandover(stateDir)
		if err != nil || pipe == own {
			continue // the successor has not recorded its pipe yet
		}
		dialCtx, cancel := context.WithTimeout(ctx, time.Second)
		connection, err := winio.DialPipeContext(dialCtx, pipe)
		cancel()
		if err == nil {
			_ = connection.Close()
			continue
		}
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
			gone()
			return
		}
	}
}

// windowsRuntimeListener is the loopback listener this generation's workers serve: the socket the previous generation
// shared (hostdproto.OpenSharedSocket), checked to be bound to the runtime address, or a fresh bind of that address
// (worker_listeners_unix.go bindRuntime on Unix). hostd never accepts on it, so it gives its completion port
// association up (Fd): only the process that accepts may hold it. A host without a runtime address starts its
// workers without one.
func windowsRuntimeListener(host hostdHost, shared []byte) (*os.File, error) {
	addresser, ok := host.(interface{ RuntimeAddress() string })
	if !ok {
		return nil, nil
	}
	address := addresser.RuntimeAddress()
	if !hostruntime.LoopbackAddress(address) {
		return nil, runtimeFailure("hostd runtime address is not a loopback address")
	}
	if shared == nil {
		listener, err := net.Listen("tcp", address)
		if err != nil {
			return nil, runtimeFailure("hostd could not bind the runtime address "+address, err)
		}
		file, err := listener.(*net.TCPListener).File()
		if err = errors.Join(err, listener.Close()); err != nil {
			if file != nil {
				_ = file.Close()
			}
			return nil, runtimeFailure("hostd could not keep the runtime listener", err)
		}
		file.Fd()
		return file, nil
	}
	handle, err := hostdproto.OpenSharedSocket(shared)
	if err != nil {
		return nil, runtimeFailure("hostd could not open the runtime listener the running generation shared", err)
	}
	// Checked on the handle: a net listener would need the completion port association the old worker holds.
	var bound string
	switch name, err := windows.Getsockname(handle); sockaddr := name.(type) {
	case *windows.SockaddrInet4:
		bound = (&net.TCPAddr{IP: sockaddr.Addr[:], Port: sockaddr.Port}).String()
	case *windows.SockaddrInet6:
		bound = (&net.TCPAddr{IP: sockaddr.Addr[:], Port: sockaddr.Port}).String()
	default:
		return nil, runtimeFailure("the shared runtime listener is not a TCP socket", err, windows.Closesocket(handle))
	}
	if bound != address {
		return nil, runtimeFailure("the shared runtime listener is bound to "+bound+", not "+address, windows.Closesocket(handle))
	}
	file := os.NewFile(uintptr(handle), "runtime-listener")
	file.Fd()
	return file, nil
}
