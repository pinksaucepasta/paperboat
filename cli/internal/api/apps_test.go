package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

// ListApps follows next_cursor to the last page: an account with more apps than one page still resolves every app.
func TestListAppsFollowsEveryPage(t *testing.T) {
	var cursors []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cursor := r.URL.Query().Get("cursor")
		cursors = append(cursors, cursor)
		if r.URL.Path != "/v1/apps" || r.URL.Query().Get("limit") != "200" {
			t.Errorf("request %s", r.URL)
		}
		switch cursor {
		case "":
			writeData(w, http.StatusOK, map[string]any{"items": []App{{ID: "app_1", Label: "Phone"}}, "total": 2, "next_cursor": "c1"})
		case "c1":
			writeData(w, http.StatusOK, map[string]any{"items": []App{{ID: "app_2", Label: "TV"}}, "total": 2})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	apps, err := New(server.URL, config.Credential{AccessToken: "token"}, nil).ListApps(context.Background())
	if err != nil || len(apps) != 2 || apps[0].ID != "app_1" || apps[1].ID != "app_2" {
		t.Fatalf("apps = %+v, %v", apps, err)
	}
	if fmt.Sprint(cursors) != "[ c1]" {
		t.Fatalf("cursors asked = %q, want the first page then c1", cursors)
	}
}

// A server that never ends its pages is bounded, not followed forever.
func TestListAppsStopsAtTheBound(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeData(w, http.StatusOK, map[string]any{"items": []App{}, "total": 0, "next_cursor": "again"})
	}))
	defer server.Close()
	if _, err := New(server.URL, config.Credential{AccessToken: "token"}, nil).ListApps(context.Background()); err == nil {
		t.Fatal("endless pages were followed to the end")
	}
}
