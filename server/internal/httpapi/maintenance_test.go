package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/maintenance"
	sharedmaintenance "github.com/pinksaucepasta/paperboat/shared/maintenance"
)

// maintenanceByFile is a server whose database is gone; set switches its machine's own maintenance.
func maintenanceByFile(t *testing.T) (state *maintenance.State, set func(text string, on bool)) {
	t.Helper()
	store, err := db.Open(config.Database{Driver: "postgres", DSN: "postgres://nobody@127.0.0.1:1/none?sslmode=disable"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	dir := t.TempDir()
	state = maintenance.New(store, dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return state, func(text string, on bool) {
		t.Helper()
		if on {
			err = maintenance.WriteFile(dir, maintenance.File{Notice: sharedmaintenance.Notice{Text: text}})
		} else {
			_, err = maintenance.RemoveFile(dir)
		}
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = state.Refresh(ctx) // the database does not answer
		if _, is := state.On(); is != on {
			t.Fatalf("maintenance on = %t, want %t", is, on)
		}
	}
}

// Every registered address is refused, in our error form and without touching anything behind it, except the ones listed
// here. A new route is refused unless it is added to this list and to servedInMaintenance.
func TestMaintenanceRefusesEveryRouteButTheListed(t *testing.T) {
	state, set := maintenanceByFile(t)
	set("New disks.", true)
	reached := false
	router := NewRouter(Options{Config: config.Default(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Maintenance: state,
		OverrideHandler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { reached = true })})
	served := regexp.MustCompile(`^(GET /(healthz|readyz|metrics)|[A-Z]+ /v1/(admin|operator)/.*|GET /v1/selfhost/runtime-readiness|POST /v1/selfhost/port-probe|POST /v1/selfhost/update/(check|report)|POST /v1/selfhost/installation/update(/start)?|GET /(helper-releases/)?tuf/.*)$`)
	routes := registeredRoutes(routerSource(t))
	if len(routes) < 300 {
		t.Fatalf("found only %d routes", len(routes))
	}
	param := regexp.MustCompile(`\{[^}]+\}`)
	for _, route := range routes {
		reached = false
		method, path, _ := strings.Cut(route, " ")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(method, param.ReplaceAllString(path, "x_1"), strings.NewReader("{}")))
		if served.MatchString(route) {
			if !reached {
				t.Errorf("%s is refused, but it must work during maintenance", route)
			}
			continue
		}
		notice, ok := sharedmaintenance.FromResponse(w.Code, w.Body.Bytes())
		wait, _ := strconv.Atoi(w.Header().Get("Retry-After"))
		if reached || !ok || notice.Text != "New disks." || wait < 60 || wait > 180 || w.Header().Get("Request-Id") == "" || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s = %d %s (Retry-After %d, reached the server %t)", route, w.Code, w.Body, wait, reached)
		}
	}
	set("", false)
	w := httptest.NewRecorder()
	if router.ServeHTTP(w, httptest.NewRequest("GET", "/v1/machines", nil)); !reached || w.Code != 200 {
		t.Fatalf("after the end = %d", w.Code)
	}
}

// The console reads the refusal from another origin.
func TestMaintenanceAnswersTheConsolesOrigin(t *testing.T) {
	state, set := maintenanceByFile(t)
	set("", true)
	cfg := config.Default()
	cfg.HTTP.AllowedOrigins = []string{"https://console.example.test"}
	router := NewRouter(Options{Config: cfg, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Maintenance: state, OverrideHandler: http.NotFoundHandler()})
	for method, want := range map[string]int{"OPTIONS": 204, "GET": 503} {
		r := httptest.NewRequest(method, "/v1/me", nil)
		r.Header.Set("Origin", "https://console.example.test")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != want || w.Header().Get("Access-Control-Allow-Origin") != "https://console.example.test" {
			t.Errorf("%s = %d %v", method, w.Code, w.Header())
		}
	}
}

// A request held when maintenance goes on ends at once with the refusal, whatever its handler answers to a caller it thinks
// has left; one that already sent something just ends.
func TestMaintenanceEndsHeldRequests(t *testing.T) {
	for _, started := range []bool{false, true} {
		state, set := maintenanceByFile(t)
		waiting := make(chan struct{})
		router := NewRouter(Options{Config: config.Default(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Maintenance: state,
			OverrideHandler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if started {
					w.WriteHeader(200)
					w.(http.Flusher).Flush()
				}
				close(waiting)
				<-r.Context().Done()
				w.Header().Set("Content-Type", "text/plain")
				w.WriteHeader(499)
				_, _ = w.Write([]byte("gone"))
			})})
		server := httptest.NewServer(router)
		defer server.Close()
		answer := make(chan *http.Response, 1)
		go func() {
			response, err := http.Get(server.URL + MachineListEventsPath)
			if err != nil {
				t.Error(err)
			}
			answer <- response
		}()
		<-waiting
		set("Back soon.", true)
		select {
		case response := <-answer:
			if response == nil {
				return
			}
			defer response.Body.Close()
			body, _ := io.ReadAll(response.Body)
			if started {
				if response.StatusCode != 200 {
					t.Fatalf("a started answer = %d %s", response.StatusCode, body)
				}
				continue
			}
			if notice, ok := sharedmaintenance.FromResponse(response.StatusCode, body); !ok || notice.Text != "Back soon." || response.Header.Get("Retry-After") == "" || !json.Valid(body) {
				t.Fatalf("a held request = %d %s", response.StatusCode, body)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a held request did not end")
		}
	}
}
