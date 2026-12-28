package containers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// Joiner adds this machine with the install line it was run with. The token is kept in memory only.
type Joiner struct {
	url, token string
	http       *http.Client
}

// JoinTarget is where the install line's server goes.
type JoinTarget struct {
	Region string `json:"region"`
	Name   string `json:"name"`
	// Node is set for a node for everyone: its DNS name (empty: it uses its address) and the domains it serves.
	Node *struct {
		EndpointHost  string `json:"endpoint_host"`
		TunnelDomain  string `json:"tunnel_domain"`
		RuntimeDomain string `json:"runtime_domain"`
	} `json:"node"`
}

// JoinRefused is the server's answer to a token or a machine it does not take; Message says what to do.
type JoinRefused struct{ Code, Message string }

func (e JoinRefused) Error() string { return e.Message }

// Passing reports a refusal that ends by itself once the server can be reached.
func (e JoinRefused) Passing() bool { return e.Code == "join_unreachable" }

// NewJoiner checks api, the HTTPS address of the server that made the install line. caPath is as in newNodeClient.
func NewJoiner(api, token, caPath string) (*Joiner, error) {
	api, err := ServerAddress(api)
	if err != nil {
		return nil, err
	}
	// The server connects back to this machine before it answers (selfhost.Service.Enroll, 45 s).
	client, err := controlClient(caPath, time.Minute)
	if err != nil {
		return nil, err
	}
	return &Joiner{url: api, token: token, http: client}, nil
}

// ServerAddress takes nothing but https://HOST or https://HOST:PORT, and writes the host in lower case: codes and keys go there.
func ServerAddress(api string) (string, error) {
	parsed, err := url.Parse(strings.TrimRight(api, "/"))
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.Path != "" || parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return "", errors.New("the server address must look like https://HOST")
	}
	parsed.Host = strings.ToLower(parsed.Host)
	return parsed.String(), nil
}

// Target asks where the server goes; a token that cannot be used is refused before anything is installed.
func (j *Joiner) Target(ctx context.Context) (JoinTarget, error) {
	var out struct {
		Data JoinTarget `json:"data"`
	}
	err := j.post(ctx, map[string]string{"token": j.token}, &out)
	return out.Data, err
}

// Add has the server claim this machine at address with its claim code.
func (j *Joiner) Add(ctx context.Context, address, code string) error {
	return j.post(ctx, map[string]string{"token": j.token, "address": address, "code": code}, &struct{}{})
}

// AddHere has the server add this machine, which is its node already, to the workspace of the install line. The node's runtime credential
// goes only to the server the machine belongs to.
func (j *Joiner) AddHere(ctx context.Context, dir string) error { return j.here(ctx, dir, false) }

// CheckHere asks whether AddHere would be refused; nothing changes.
func (j *Joiner) CheckHere(ctx context.Context, dir string) error { return j.here(ctx, dir, true) }

func (j *Joiner) here(ctx context.Context, dir string, check bool) error {
	node, err := OpenUpdateNode(dir)
	if err != nil {
		return err
	}
	if server, err := ServerAddress(node.ControlURL()); err != nil || server != j.url {
		return JoinRefused{"join_refused", "This machine is a node of the Paperboat server " + node.ControlURL() + ", and this install command is of another one. Check that you copied the right command. To move this machine, run pbh uninstall --remove-data, which deletes its data here, then the install command again."}
	}
	payload, err := json.Marshal(map[string]any{"token": j.token, "check": check})
	if err != nil {
		return err
	}
	return postJoin(ctx, j.http, j.url+"/v1/selfhost/join", payload, &struct{}{}, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+node.node.credential) })
}

func (j *Joiner) post(ctx context.Context, in, out any) error {
	payload, err := json.Marshal(in)
	if err != nil {
		return err
	}
	return postJoin(ctx, j.http, j.url+"/v1/selfhost/join", payload, out, nil)
}

// postJoin sends payload and decodes the answer into out. sign, when set, signs the request.
func postJoin(ctx context.Context, client *http.Client, url string, payload []byte, out any, sign func(*http.Request)) error {
	ctx = reporting.WithSupportReference(ctx, reporting.Reference())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if sign != nil {
		sign(req)
	}
	sent := sendReference(ctx, req)
	response, err := client.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 16<<10))
	if err != nil {
		return err
	}
	if response.StatusCode == http.StatusOK {
		if json.Unmarshal(body, out) != nil {
			return errors.New("the answer to the install command is invalid")
		}
		return nil
	}
	var refusal struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &refusal)
	if (strings.HasPrefix(refusal.Error.Code, "join_") || refusal.Error.Code == "part_runs_elsewhere" || refusal.Error.Code == "selfhost_limit") && refusal.Error.Message != "" {
		return JoinRefused{refusal.Error.Code, refusal.Error.Message}
	}
	return ResponseError{Step: "add this node", Status: response.StatusCode, SupportReference: answeredReference(response, sent), Message: refusal.Error.Message}
}
