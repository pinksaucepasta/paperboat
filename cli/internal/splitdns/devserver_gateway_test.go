package splitdns

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// These tests put the real gateway (Proxy.ServeHTTP) in front of real dev servers installed from npm, as a
// browser reaches them by a name: the page loads, the hot-reload websocket connects and a file edit reloads.
// They need node and the network, so they run only where PB_DEVSERVER_TEST=1 (tools/ci-job.sh cli, dev server step).

type realDevServer struct {
	dir  string
	port int
	log  *bytes.Buffer
}

// startRealDevServer installs packages with npm into a temp project and runs `node <script> <args>` in it.
func startRealDevServer(t *testing.T, packages []string, files map[string]string, script string, args func(port int) []string) *realDevServer {
	t.Helper()
	if os.Getenv("PB_DEVSERVER_TEST") != "1" {
		t.Skip("set PB_DEVSERVER_TEST=1 (needs node and npm) to run the gateway in front of real dev servers")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatalf("PB_DEVSERVER_TEST=1 needs node: %v", err)
	}
	dir := t.TempDir()
	files["package.json"] = `{"private":true}`
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	install := exec.Command("npm", append([]string{"install", "--no-audit", "--no-fund", "--loglevel=error"}, packages...)...)
	install.Dir = dir
	if out, err := install.CombinedOutput(); err != nil {
		t.Fatalf("npm install %v: %v\n%s", packages, err, out)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	server := &realDevServer{dir: dir, port: port, log: &bytes.Buffer{}}
	command := exec.Command(node, append([]string{script}, args(port)...)...)
	command.Dir, command.Stdout, command.Stderr = dir, server.log, server.log
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = command.Process.Kill()
		_ = command.Wait()
		if t.Failed() {
			t.Logf("dev server output:\n%s", server.log.String())
		}
	})
	for deadline := time.Now().Add(90 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		if connection, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second); err == nil {
			_ = connection.Close()
			return server
		}
		if time.Now().After(deadline) {
			t.Fatalf("dev server did not listen on %d", port)
		}
	}
}

// browser is an HTTP client that reaches the gateway under name, as a browser opening https://name does.
func gatewayBrowser(t *testing.T, server *realDevServer) (name string, client *http.Client) {
	t.Helper()
	name = fmt.Sprintf("%d.studio.%s", server.port, testBrowserDomain)
	proxy, err := NewProxy(ProxyConfig{Domain: testBrowserDomain, DialContext: (&net.Dialer{}).DialContext,
		Routes: map[string]BrowserRoute{name: {Address: netip.MustParseAddr("127.0.0.1"), Port: server.port, MachineID: "m1"}}})
	if err != nil {
		t.Fatal(err)
	}
	gateway := httptest.NewServer(proxy)
	t.Cleanup(gateway.Close)
	transport := &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, gateway.Listener.Addr().String())
	}}
	t.Cleanup(transport.CloseIdleConnections)
	return name, &http.Client{Transport: transport, Timeout: 30 * time.Second}
}

func browserGet(t *testing.T, client *http.Client, url string) string {
	t.Helper()
	response, err := client.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d %q", url, response.StatusCode, body)
	}
	return string(body)
}

// readUntil reads websocket messages until one contains want, and fails on timeout.
func readUntil(t *testing.T, ctx context.Context, connection *websocket.Conn, want string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	for {
		_, data, err := connection.Read(ctx)
		if err != nil {
			t.Fatalf("waiting for %q on the hot-reload websocket: %v", want, err)
		}
		if strings.Contains(string(data), want) {
			return string(data)
		}
	}
}

func TestGatewayRealDevServerVite(t *testing.T) {
	server := startRealDevServer(t, []string{"vite@6"}, map[string]string{
		"index.html": `<!doctype html><script type="module" src="/main.js"></script>`,
		"main.js":    `document.body.textContent = "v1"; if (import.meta.hot) import.meta.hot.accept()`,
	}, "node_modules/vite/bin/vite.js", func(port int) []string {
		return []string{"--port", fmt.Sprint(port), "--host", "127.0.0.1", "--strictPort"}
	})
	name, client := gatewayBrowser(t, server)
	base := "http://" + name

	if page := browserGet(t, client, base+"/"); !strings.Contains(page, "/@vite/client") {
		t.Fatalf("page = %q", page)
	}
	if module := browserGet(t, client, base+"/main.js"); !strings.Contains(module, "v1") {
		t.Fatalf("main.js = %q", module)
	}
	token := regexp.MustCompile(`wsToken = "([^"]+)"`).FindStringSubmatch(browserGet(t, client, base+"/@vite/client"))
	if token == nil {
		t.Fatal("no websocket token in /@vite/client")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	connection, _, err := websocket.Dial(ctx, "ws://"+name+"/?token="+token[1], &websocket.DialOptions{HTTPClient: client,
		Subprotocols: []string{"vite-hmr"}, HTTPHeader: http.Header{"Origin": {base}}})
	if err != nil {
		t.Fatalf("the hot-reload websocket did not connect through the gateway: %v", err)
	}
	defer connection.CloseNow()
	readUntil(t, ctx, connection, `"type":"connected"`)

	if err := os.WriteFile(filepath.Join(server.dir, "main.js"), []byte(`document.body.textContent = "v2"; if (import.meta.hot) import.meta.hot.accept()`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("hot update message: %s", readUntil(t, ctx, connection, `"type":"update"`))
	if module := browserGet(t, client, base+"/main.js"); !strings.Contains(module, "v2") {
		t.Fatalf("main.js after the edit = %q", module)
	}
}

func TestGatewayRealDevServerWebpack(t *testing.T) {
	server := startRealDevServer(t, []string{"webpack@5", "webpack-cli@5", "webpack-dev-server@5"}, map[string]string{
		"public/index.html": `<!doctype html><script src="/main.js"></script>`,
		"src/index.js":      `document.body.textContent = "v1"`,
		"webpack.config.js": `module.exports = { mode: "development", entry: "./src/index.js", devServer: { host: "127.0.0.1", static: __dirname + "/public", hot: true, open: false } }`,
	}, "node_modules/webpack-cli/bin/cli.js", func(port int) []string { return []string{"serve", "--port", fmt.Sprint(port)} })
	name, client := gatewayBrowser(t, server)
	base := "http://" + name

	if page := browserGet(t, client, base+"/"); !strings.Contains(page, "main.js") {
		t.Fatalf("page = %q", page)
	}
	if bundle := browserGet(t, client, base+"/main.js"); !strings.Contains(bundle, "v1") {
		t.Fatal("main.js does not hold the app")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	connection, _, err := websocket.Dial(ctx, "ws://"+name+"/ws", &websocket.DialOptions{HTTPClient: client, HTTPHeader: http.Header{"Origin": {base}}})
	if err != nil {
		t.Fatalf("the hot-reload websocket did not connect through the gateway: %v", err)
	}
	defer connection.CloseNow()
	readUntil(t, ctx, connection, `"type":"ok"`)

	if err := os.WriteFile(filepath.Join(server.dir, "src/index.js"), []byte(`document.body.textContent = "v2"`), 0o644); err != nil {
		t.Fatal(err)
	}
	readUntil(t, ctx, connection, `"type":"invalid"`)
	readUntil(t, ctx, connection, `"type":"ok"`)
	if bundle := browserGet(t, client, base+"/main.js"); !strings.Contains(bundle, "v2") {
		t.Fatal("main.js after the edit does not hold the new code")
	}
}
