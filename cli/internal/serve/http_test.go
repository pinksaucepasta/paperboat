package serve

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSingleFileSupportsRangeAndDisposition(t *testing.T) {
	file := filepath.Join(t.TempDir(), "report.bin")
	if err := os.WriteFile(file, []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	source := mustResolveSource(t, file)
	handler, err := NewHandler(HandlerConfig{Source: source})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("Range", "bytes=2-5")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusPartialContent || recorder.Body.String() != "2345" {
		t.Fatalf("response = %d %q", recorder.Code, recorder.Body.String())
	}
	if recorder.Header().Get("Content-Disposition") != "attachment" || recorder.Header().Get("X-Robots-Tag") == "" {
		t.Fatalf("headers = %#v", recorder.Header())
	}
}

func TestDirectoryIndexNoListingAndSPA(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "index.html"), "home")
	mustWrite(t, filepath.Join(root, "app.js"), "asset")
	mustWrite(t, filepath.Join(root, "empty", "hidden.txt"), "hidden")
	source := mustResolveSource(t, root)
	handler, err := NewHandler(HandlerConfig{Source: source, SPA: true})
	if err != nil {
		t.Fatal(err)
	}
	assertResponse(t, handler, "/", "", http.StatusOK, "home")
	assertResponse(t, handler, "/dashboard", "text/html", http.StatusOK, "home")
	assertResponse(t, handler, "/missing.js", "text/html", http.StatusNotFound, "404 page not found\n")
	plainHandler, err := NewHandler(HandlerConfig{Source: source})
	if err != nil {
		t.Fatal(err)
	}
	assertResponse(t, plainHandler, "/empty/", "", http.StatusNotFound, "404 page not found\n")
}

func TestDirectoryDeniesDotfilesTraversalAndSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.txt")
	mustWrite(t, filepath.Join(root, "index.html"), "home")
	mustWrite(t, filepath.Join(root, ".secret"), "dotfile")
	mustWrite(t, filepath.Join(root, "secret.txt"), "inside-but-traversal-must-still-fail")
	mustWrite(t, outside, "outside")
	if err := os.Symlink(outside, filepath.Join(root, "escape.txt")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlinks unavailable: %v", err)
		}
		t.Fatal(err)
	}
	source := mustResolveSource(t, root)
	handler, err := NewHandler(HandlerConfig{Source: source})
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"/.secret", "/../secret.txt", "/escape.txt", "/.well-known/value"} {
		request := httptest.NewRequest(http.MethodGet, target, nil)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusNotFound || strings.Contains(recorder.Body.String(), "outside") || strings.Contains(recorder.Body.String(), "dotfile") {
			t.Errorf("%s response = %d %q", target, recorder.Code, recorder.Body.String())
		}
	}
}

func TestSingleFileSupportsConditionalRequest(t *testing.T) {
	file := filepath.Join(t.TempDir(), "report.txt")
	mustWrite(t, file, "report")
	source := mustResolveSource(t, file)
	handler, _ := NewHandler(HandlerConfig{Source: source})
	info, _ := os.Stat(file)
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("If-Modified-Since", info.ModTime().UTC().Format(http.TimeFormat))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNotModified || recorder.Body.Len() != 0 {
		t.Fatalf("response = %d %q", recorder.Code, recorder.Body.String())
	}
}

func TestSourceReplacementReturnsGone(t *testing.T) {
	directory := t.TempDir()
	file := filepath.Join(directory, "page.html")
	mustWrite(t, file, "original")
	source := mustResolveSource(t, file)
	handler, _ := NewHandler(HandlerConfig{Source: source})
	if err := os.Rename(file, file+".old"); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, file, "replacement")
	assertResponse(t, handler, "/", "", http.StatusGone, "source unavailable\n")
}

func TestServerBindsLoopbackAndServes(t *testing.T) {
	server, err := Start(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(writer, "ok") }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Shutdown(context.Background()) })
	response, err := http.Get("http://" + server.listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	if string(body) != "ok" || server.Port() == 0 {
		t.Fatalf("port=%d body=%q", server.Port(), body)
	}
}

type closeFailureHandler struct {
	closeErr   error
	closeCalls int
}

func (closeFailureHandler) ServeHTTP(http.ResponseWriter, *http.Request) {}

func (h *closeFailureHandler) Close() error {
	h.closeCalls++
	return h.closeErr
}

func TestServerShutdownPreservesHandlerCloseCauseWithoutExposingPath(t *testing.T) {
	privatePath := filepath.Join(t.TempDir(), "PRIVATE-handler-state")
	handler := &closeFailureHandler{closeErr: &os.PathError{Op: "close", Path: privatePath, Err: os.ErrPermission}}
	server, err := Start(handler)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		shutdownErr := server.Shutdown(context.Background())
		if !errors.Is(shutdownErr, os.ErrPermission) {
			t.Fatalf("Shutdown error lost handler close cause: %v", shutdownErr)
		}
		if strings.Contains(shutdownErr.Error(), privatePath) {
			t.Fatalf("Shutdown error exposes handler path: %v", shutdownErr)
		}
	}
	if handler.closeCalls != 1 {
		t.Fatalf("handler Close called %d times", handler.closeCalls)
	}
}

func assertResponse(t *testing.T, handler http.Handler, target, accept string, status int, body string) {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	if accept != "" {
		request.Header.Set("Accept", accept)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != status || recorder.Body.String() != body {
		t.Fatalf("%s response = %d %q", target, recorder.Code, recorder.Body.String())
	}
}

// mustResolveSource builds the identity-pinned Source the deleted
// ResolveSource constructor used to return (canonical path plus stat), for
// tests of the live handler and foreground workflows.
func mustResolveSource(t *testing.T, path string) Source {
	t.Helper()
	absolute, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		t.Fatal(err)
	}
	canonical = filepath.Clean(canonical)
	info, err := os.Stat(canonical)
	if err != nil {
		t.Fatal(err)
	}
	kind := SourceFile
	if info.IsDir() {
		kind = SourceDirectory
	} else if !info.Mode().IsRegular() {
		t.Fatalf("serve source %q is neither a regular file nor a directory", path)
	}
	return Source{Path: canonical, Kind: kind, info: info}
}

func mustWrite(t *testing.T, name, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
