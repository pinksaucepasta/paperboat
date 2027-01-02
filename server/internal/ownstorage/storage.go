package ownstorage

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
	"github.com/pinksaucepasta/paperboat/server/internal/serversettings"
)

// Setting is the S3 an admin set in the admin panel (serversettings): a Place, its secret key the setting's secret.
const Setting = "file_storage"

// ErrKeyLost means: the stored secret key was encrypted with a key this server no longer has.
var ErrKeyLost = errors.New("the file storage's secret key can no longer be decrypted")

// Place is one bucket, with the keys to it.
type Place struct {
	Endpoint  string `json:"endpoint"`
	Region    string `json:"region"`
	Bucket    string `json:"bucket"`
	PathStyle bool   `json:"path_style"`
	AccessKey string `json:"access_key"`
	SecretKey string `json:"-"`
	// Machine: another machine of the installation runs it, so its address is Storage.MachineEndpoint.
	Machine bool `json:"machine,omitempty"`
	// InternalAddress is set for the storage pbh runs beside the server only (config.Diagnostics).
	InternalAddress string `json:"-"`
}

// Same reports whether both are one place, whatever their keys: what is stored in one is in the other.
func (p Place) Same(o Place) bool {
	origin := func(v string) string { return strings.ToLower(strings.TrimRight(strings.TrimSpace(v), "/")) }
	return origin(p.Endpoint) == origin(o.Endpoint) && p.Region == o.Region && p.Bucket == o.Bucket && p.PathStyle == o.PathStyle
}

// Storage is where this server keeps files: the S3 an admin set, else Here, the storage pbh runs beside the server (nil
// without one). It is read at every use, so every server process changes to another place at once.
type Storage struct {
	DB      *db.DB
	Here    *Place
	Timeout time.Duration
	// MachineEndpoint is the address of the storage that pbh runs on another machine, as the settings give it now.
	MachineEndpoint string
	// Transport is for tests: how the S3 an admin set is reached.
	Transport http.RoundTripper

	once sync.Once
	here *http.Client
}

// Current is the place that holds now; nil when the server has no file storage. q is the pool or the caller's transaction.
func (s *Storage) Current(ctx context.Context, q serversettings.Queryer) (*Place, error) {
	set, err := s.Set(ctx, q)
	if err != nil || set != nil {
		return set, err
	}
	return s.Here, nil
}

// Set is the S3 an admin set; nil when there is none. With ErrKeyLost the place comes without its secret key.
func (s *Storage) Set(ctx context.Context, q serversettings.Queryer) (*Place, error) {
	place, sealed, set, err := serversettings.Get[Place](ctx, q, Setting)
	if err != nil || !set {
		return nil, err
	}
	if place.Machine {
		place.Endpoint = s.MachineEndpoint
	}
	secret, err := s.DB.Unseal(sealed)
	if errors.Is(err, secrets.ErrDecrypt) {
		return &place, fmt.Errorf("%w: %w", ErrKeyLost, err)
	}
	if err != nil {
		return nil, err
	}
	place.SecretKey = string(secret)
	return &place, nil
}

// Client is how the server itself reaches place.
func (s *Storage) Client(place Place) *http.Client {
	if place.InternalAddress != "" {
		s.once.Do(func() { s.here = Client(place.Endpoint, place.InternalAddress, s.Timeout) })
		return s.here
	}
	client := Client(place.Endpoint, "", s.Timeout)
	client.Transport = s.Transport
	return client
}
