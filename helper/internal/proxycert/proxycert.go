// Package proxycert keeps the certificate of this machine's HTTPS proxy. The machine makes the private key and sends the server a
// signing request; the server proves the names over DNS, so no port has to be open, and renews. The private key never leaves the
// machine.
package proxycert

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

const (
	// File in Dir holds the chain and its key in one file, so a change of both is one rename; Caddy's tls directive takes it for
	// both of its arguments. Mount the directory, not the file.
	File = containers.ProxyCertificateFile
	// requestFile holds the key and the signing request sent to the server.
	requestFile = "request.pem"

	path        = "/v1/selfhost/installation/certificate"
	askEvery    = time.Minute
	askFirst    = 5 * time.Second // until there is a certificate
	callTimeout = 30 * time.Second
	maxAnswer   = 256 << 10
)

// Keeper keeps File in Dir current.
type Keeper struct {
	Dir       string // owner-only
	Server    string // https://api.example.com
	Client    *http.Client
	MachineID string
	Key       ed25519.PrivateKey // the machine's own, which signs its requests
	// Changed is called after File changed: the proxy loads it.
	Changed func(context.Context) error
	// Names is called once after every start and every Changed, and again until it returns no error: this machine takes over the names
	// of its certificate. A start checks them too, since the last one may have ended before it was done.
	Names func(context.Context) error
	// Failed is told every failure; the next try is askEvery later.
	Failed func(error)

	unloaded bool // Changed failed: called again
	named    bool // Names is done for the certificate in File
}

// Run asks until ctx ends.
func (k *Keeper) Run(ctx context.Context) error {
	for {
		have, err := k.once(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		pause := askEvery
		if err != nil {
			k.Failed(err)
		} else if !have {
			pause = askFirst
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
	}
}

type answer struct {
	Names          []string `json:"names"`
	CertificatePEM string   `json:"certificate_pem"`
}

var errNames = errors.New("the names of this machine changed")

// once asks for the certificate and reports whether the machine has what it needs.
func (k *Keeper) once(ctx context.Context) (have bool, err error) {
	key, request, err := k.request()
	if err != nil {
		return false, err
	}
	var got answer
	if request != "" {
		got, err = k.ask(ctx, request)
	}
	if request == "" || errors.Is(err, errNames) {
		if got, err = k.ask(ctx, ""); err != nil {
			return false, err
		}
		if len(got.Names) == 0 { // no part of this machine has a name
			return true, nil
		}
		if key, request, err = k.newRequest(got.Names); err != nil {
			return false, err
		}
		got, err = k.ask(ctx, request)
	}
	if err != nil || got.CertificatePEM == "" {
		return false, err
	}
	whole := append([]byte(got.CertificatePEM), key...)
	current, err := os.ReadFile(filepath.Join(k.Dir, File))
	if err == nil && bytes.Equal(current, whole) {
		return true, k.load(ctx)
	}
	if err = usable(whole, got.Names); err != nil {
		return false, err
	}
	if err = containers.WritePrivateFile(filepath.Join(k.Dir, File), whole); err != nil {
		return false, err
	}
	k.unloaded = true
	return true, k.load(ctx)
}

func (k *Keeper) load(ctx context.Context) error {
	if k.unloaded {
		if err := k.Changed(ctx); err != nil {
			return err
		}
		k.unloaded, k.named = false, false
	}
	if k.named {
		return nil
	}
	err := k.Names(ctx)
	k.named = err == nil
	return err
}

// usable refuses a certificate the proxy could not serve: another key, a name missing, not valid now.
func usable(whole []byte, names []string) error {
	pair, err := tls.X509KeyPair(whole, whole)
	if err != nil {
		return errors.New("the certificate does not belong to this machine's key")
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil || !time.Now().Before(leaf.NotAfter) {
		return errors.New("the certificate is not valid now; check this machine's clock")
	}
	for _, name := range names {
		if leaf.VerifyHostname(name) != nil {
			return fmt.Errorf("the certificate does not cover %s", name)
		}
	}
	return nil
}

// request reads the key and the signing request made earlier, both empty when there is none.
func (k *Keeper) request() (key []byte, request string, err error) {
	raw, err := os.ReadFile(filepath.Join(k.Dir, requestFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	first, rest := pem.Decode(raw)
	second, _ := pem.Decode(rest)
	if first == nil || second == nil || first.Type != "PRIVATE KEY" || second.Type != "CERTIFICATE REQUEST" {
		return nil, "", nil // damaged: made again
	}
	return pem.EncodeToMemory(first), string(pem.EncodeToMemory(second)), nil
}

// newRequest makes a key and a signing request for names, and keeps both before the server hears of them.
func (k *Keeper) newRequest(names []string) (keyPEM []byte, request string, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, "", err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, "", err
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{DNSNames: slices.Clone(names)}, key)
	if err != nil {
		return nil, "", err
	}
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	request = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}))
	return keyPEM, request, containers.WritePrivateFile(filepath.Join(k.Dir, requestFile), append(slices.Clone(keyPEM), request...))
}

func (k *Keeper) ask(ctx context.Context, request string) (answer, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	body, err := json.Marshal(map[string]string{"request": request})
	if err != nil {
		return answer{}, err
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, k.Server+path, bytes.NewReader(body))
	if err != nil {
		return answer{}, err
	}
	r.Header.Set("Content-Type", "application/json")
	installation.Sign(r, k.MachineID, k.Key, body)
	response, err := k.Client.Do(r)
	if err != nil {
		return answer{}, fmt.Errorf("ask the server for this machine's certificate: %w", err)
	}
	defer response.Body.Close()
	var out struct {
		Data  answer `json:"data"`
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxAnswer))
	if err != nil {
		return answer{}, fmt.Errorf("read the server's answer about this machine's certificate: %w", err)
	}
	decodeErr := json.Unmarshal(raw, &out)
	switch {
	case out.Error.Code == "certificate_names_changed":
		return answer{}, errNames
	case response.StatusCode != http.StatusOK && out.Error.Message != "":
		return answer{}, fmt.Errorf("the server gave no certificate: %s", out.Error.Message)
	case response.StatusCode != http.StatusOK || decodeErr != nil:
		return answer{}, fmt.Errorf("the server gave no certificate: HTTP %d", response.StatusCode)
	}
	return out.Data, nil
}
