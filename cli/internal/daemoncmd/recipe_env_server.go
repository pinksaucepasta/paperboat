package daemoncmd

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/systemenv"
)

// recipeEnvCacheTTL bounds how often shells starting on the machine reach the server: every hook in
// that window gets the same answer.
const recipeEnvCacheTTL = 30 * time.Second

// recipeEnvServer serves the recipe's vault ENV to local users' machine-wide hooks over a socket every
// local user may connect to: the recipe author asked for these values in every shell of every user.
// The recipe key stays readable by its owner only; pb runs as that owner to open the vaults.
type recipeEnvServer struct {
	env systemenv.Env
	run recipeRunner
	now func() time.Time

	mu      sync.Mutex
	values  []string
	fetched time.Time
}

func (s *recipeEnvServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || r.URL.Path != systemenv.ValuesPath {
		http.NotFound(w, r)
		return
	}
	values := []string{}
	// Only while the machine-wide hook is installed (the recipe did not set "env": {"shell": false}).
	if _, err := os.Stat(s.env.RecordPath()); err == nil {
		var err error
		if values, err = s.load(r.Context()); err != nil {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string][]string{"values": values})
}

func (s *recipeEnvServer) load(ctx context.Context) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.values != nil && s.now().Sub(s.fetched) < recipeEnvCacheTTL {
		return s.values, nil
	}
	out, err := s.run(ctx, "env", "hook", "--recipe-values")
	if err != nil {
		return nil, err
	}
	var body struct {
		Values []string `json:"values"`
	}
	if len(out) > systemenv.MaxResponse {
		return nil, errors.New("recipe values too large")
	}
	if err := json.Unmarshal(out, &body); err != nil {
		return nil, err
	}
	if body.Values == nil {
		body.Values = []string{}
	}
	s.values, s.fetched = body.Values, s.now()
	return s.values, nil
}

// serveRecipeEnvironment listens on the values socket until ctx ends.
func serveRecipeEnvironment(ctx context.Context, env systemenv.Env, run recipeRunner) error {
	path := env.SocketPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSocket != 0 {
		_ = os.Remove(path) // a socket left by an earlier daemon
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	if err := os.Chmod(path, 0o666); err != nil {
		_ = listener.Close()
		return err
	}
	server := &http.Server{Handler: &recipeEnvServer{env: env, run: run, now: time.Now}, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: recipeRunTimeout + 10*time.Second}
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()
	err = server.Serve(listener)
	_ = os.Remove(path)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
