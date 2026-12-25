package tunnelmanager

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/cli/internal/transfername"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// ErrSharedFileUnavailable means a file temporary tunnel's Inbox file is gone or the Inbox cannot be read.
var ErrSharedFileUnavailable = errors.New("shared inbox file is unavailable")

// sharedFileSandbox is the policy for documents that could run script (HTML, SVG): an opaque origin with
// no script, forms or plugins, loading only inline styles and images, as raw.githubusercontent.com does
// for user files ("default-src 'none'; style-src 'unsafe-inline'; sandbox").
const sharedFileSandbox = "sandbox; default-src 'none'; style-src 'unsafe-inline' https:; img-src data: https:; media-src data: https:; font-src data: https:"

// sharedFileTypes are the files that open in the browser; anything else downloads.
var sharedFileTypes = map[string]string{
	".html": "text/html; charset=utf-8", ".htm": "text/html; charset=utf-8",
	".md": "text/plain; charset=utf-8", ".markdown": "text/plain; charset=utf-8", ".txt": "text/plain; charset=utf-8",
	".log": "text/plain; charset=utf-8", ".csv": "text/plain; charset=utf-8", ".json": "application/json",
	".pdf": "application/pdf", ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif",
	".webp": "image/webp", ".avif": "image/avif", ".svg": "image/svg+xml",
}

// dialFileOrigin is the origin of a "file" temporary tunnel: an in-process HTTP server for the Inbox files
// and folders whose ids are the target address, reached over a pipe, so every carrier path (public, inspected, browser)
// forwards to it like any HTTP origin. The ids are resolved in the Inbox folder, never as paths.
func dialFileOrigin(inboxPath func() (string, error), address string) (net.Conn, error) {
	if inboxPath == nil {
		return nil, ErrSharedFileUnavailable
	}
	root, err := inboxPath()
	if err != nil || root == "" {
		return nil, errors.Join(ErrSharedFileUnavailable, err)
	}
	// A missing file is not a dial failure: the edge would answer 502; sharedFileHandler answers 404.
	client, server := net.Pipe()
	listener := &pipeListener{conn: &closeNotifyConn{Conn: server, closed: make(chan struct{})}}
	go func() {
		defer safego.Report()
		_ = (&http.Server{Handler: httpaccess.Wrap(httpaccess.Options{Server: "shared_file", FailuresOnly: true}, sharedFileHandler(root, connectorprotocol.SharedFileIDs(address))), ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 90 * time.Second}).Serve(listener)
	}()
	return client, nil
}

// sharedFileHandler serves what ids name. One file is at "/" only, as Tailscale's serve does for a single file
// (ipn/ipnlocal/serve.go serveFileOrDirectory), with ranges and conditional requests from ServeContent. One folder, and
// several files and folders, are pages (folder_origin.go).
func sharedFileHandler(root string, ids []string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "Method not allowed.", http.StatusMethodNotAllowed)
			return
		}
		if len(ids) != 1 {
			serveSharedItems(w, r, root, ids)
			return
		}
		folder, entry, err := inbox.OpenFolder(root, ids[0])
		if err == nil {
			defer folder.Close()
			serveSharedFolder(w, r, folder, entry.Name)
			return
		}
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		handle, file, err := inbox.Open(root, ids[0])
		serveSharedFile(w, r, handle, file, err)
	})
}

// serveSharedFile answers with one opened file, or says that it is gone.
func serveSharedFile(w http.ResponseWriter, r *http.Request, handle *os.File, file inbox.File, err error) {
	if err != nil {
		http.Error(w, "This shared file is no longer available.", http.StatusNotFound)
		return
	}
	defer handle.Close()
	contentType, inline := sharedFileTypes[strings.ToLower(filepath.Ext(file.Name))]
	disposition := "inline"
	if !inline {
		contentType, disposition = "application/octet-stream", "attachment"
	}
	sharedHeaders(w, contentType, disposition, file.Name)
	if strings.HasPrefix(contentType, "text/html") || contentType == "image/svg+xml" {
		w.Header().Set("Content-Security-Policy", sharedFileSandbox)
	}
	// Exactly the size Open saw: a file that grows while it is served is cut off, not extended.
	http.ServeContent(w, r, file.Name, file.ReceivedAt, io.NewSectionReader(handle, 0, file.Size))
}

func sharedHeaders(w http.ResponseWriter, contentType, disposition, name string) {
	header := w.Header()
	header.Set("Content-Type", contentType)
	header.Set("Content-Disposition", disposition+"; filename*=UTF-8''"+url.PathEscape(transfername.Portable(name)))
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("Cache-Control", "private, no-cache")
}

// pipeListener hands its one connection to http.Server, then blocks until that connection closes.
type pipeListener struct {
	once sync.Once
	conn *closeNotifyConn
}

func (l *pipeListener) Accept() (net.Conn, error) {
	var first net.Conn
	l.once.Do(func() { first = l.conn })
	if first != nil {
		return first, nil
	}
	<-l.conn.closed
	return nil, net.ErrClosed
}

func (l *pipeListener) Close() error   { return nil }
func (l *pipeListener) Addr() net.Addr { return l.conn.LocalAddr() }

type closeNotifyConn struct {
	net.Conn
	once   sync.Once
	closed chan struct{}
}

func (c *closeNotifyConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}
