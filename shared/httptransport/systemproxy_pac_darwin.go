//go:build darwin

package httptransport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// macOS runs the PAC script in CFNetwork (CFNetworkCopyProxiesForAutoConfigurationScript, the engine Safari and
// URLSession use) through the JavaScript-for-Automation bridge: pb builds without cgo. pb downloads the script
// itself, directly, since the script names the proxy and must not need one.

const pacJXA = `ObjC.import('Foundation');
ObjC.bindFunction('CFNetworkCopyProxiesForAutoConfigurationScript', ['id', ['id', 'id', 'void *']]);
function run(argv) {
  var script = $.NSString.alloc.initWithContentsOfFileEncodingError($(argv[0]), $.NSUTF8StringEncoding, null);
  var target = $.NSURL.URLWithString($(argv[1]));
  if (!script || script.isNil() || !target || target.isNil()) { throw new Error('invalid PAC input'); }
  var list = ObjC.deepUnwrap($.CFNetworkCopyProxiesForAutoConfigurationScript(script, target, null));
  if (!list) { throw new Error('PAC script failed'); }
  var out = [];
  for (var i = 0; i < list.length; i++) {
    var p = list[i], type = p.kCFProxyTypeKey;
    if (type === 'kCFProxyTypeNone') { out.push('DIRECT'); }
    else if (type === 'kCFProxyTypeHTTP' || type === 'kCFProxyTypeHTTPS') { out.push('PROXY ' + p.kCFProxyHostNameKey + ':' + p.kCFProxyPortNumberKey); }
    else { out.push('SOCKS ' + p.kCFProxyHostNameKey + ':' + p.kCFProxyPortNumberKey); }
  }
  return out.join('; ');
}`

func init() { pacEvaluate = cfNetworkEvaluate }

var pacScript struct {
	sync.Mutex
	url  string
	at   time.Time
	body []byte
}

func cfNetworkEvaluate(ctx context.Context, snapshot ProxySnapshot, target *url.URL) (string, error) {
	if snapshot.PACURL == "" { // WPAD discovery alone (ProxyAutoDiscoveryEnable) is not run: direct, as before
		return "DIRECT", nil
	}
	body, err := cachedPACScript(ctx, snapshot.PACURL)
	if err != nil {
		return "", err
	}
	// A private file per evaluation (0600 from CreateTemp), removed when it ends: concurrent runs never share one.
	file, err := os.CreateTemp("", "paperboat-pac-*.js")
	if err != nil {
		return "", err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(body)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return "", err
	}
	out, err := exec.CommandContext(ctx, "/usr/bin/osascript", "-l", "JavaScript", "-e", pacJXA, file.Name(), target.String()).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) > 0 {
			return "", fmt.Errorf("run PAC script: %w: %.200s", err, strings.TrimSpace(string(exit.Stderr)))
		}
		return "", fmt.Errorf("run PAC script: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// cachedPACScript downloads the script at most once per pacCacheTTL.
func cachedPACScript(ctx context.Context, raw string) ([]byte, error) {
	pacScript.Lock()
	defer pacScript.Unlock()
	if pacScript.url == raw && time.Since(pacScript.at) < pacCacheTTL {
		return pacScript.body, nil
	}
	body, err := fetchPACScript(ctx, raw)
	if err != nil {
		return nil, err
	}
	pacScript.url, pacScript.at, pacScript.body = raw, time.Now(), body
	return body, nil
}

func fetchPACScript(ctx context.Context, raw string) ([]byte, error) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	var reader io.ReadCloser
	switch parsed.Scheme {
	case "file":
		if reader, err = os.Open(parsed.Path); err != nil {
			return nil, err
		}
	case "http", "https":
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
		if err != nil {
			return nil, err
		}
		client := &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}, Timeout: pacTimeout}
		response, err := client.Do(request)
		if err != nil {
			return nil, err
		}
		if response.StatusCode != http.StatusOK {
			response.Body.Close()
			return nil, fmt.Errorf("PAC script: HTTP %d", response.StatusCode)
		}
		reader = response.Body
	default:
		return nil, fmt.Errorf("PAC script: unsupported URL scheme %q", parsed.Scheme)
	}
	defer reader.Close()
	body, err := io.ReadAll(io.LimitReader(reader, pacScriptMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > pacScriptMaxBytes {
		return nil, errors.New("PAC script is larger than 1 MiB")
	}
	return body, nil
}
