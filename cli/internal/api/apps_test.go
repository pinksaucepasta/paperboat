package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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

// A cursor the server sends twice in a row stops the listing at once, with an error that says so (not after 50 requests).
func TestListAppsStopsOnARepeatedCursor(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		writeData(w, http.StatusOK, map[string]any{"items": []App{}, "total": 0, "next_cursor": "again"})
	}))
	defer server.Close()
	_, err := New(server.URL, config.Credential{AccessToken: "token"}, nil).ListApps(context.Background())
	if err == nil || !strings.Contains(err.Error(), "repeated") || requests != 2 {
		t.Fatalf("err = %v after %d requests; want a repeated-cursor error after 2", err, requests)
	}
}

// Pages that keep coming with fresh cursors are bounded, not followed forever.
func TestListAppsStopsAtTheBound(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		writeData(w, http.StatusOK, map[string]any{"items": []App{}, "total": 0, "next_cursor": fmt.Sprint("c", requests)})
	}))
	defer server.Close()
	if _, err := New(server.URL, config.Credential{AccessToken: "token"}, nil).ListApps(context.Background()); err == nil || requests != maxAppPages {
		t.Fatalf("err = %v after %d requests; want an error after %d", err, requests, maxAppPages)
	}
}

func TestRenameAppPatchesTheAppAndReadsItBack(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/apps/app_1" {
			t.Errorf("request %s %s", r.Method, r.URL)
		}
		if r.Method == http.MethodPatch {
			body, _ := io.ReadAll(r.Body)
			if string(body) != `{"label":"Kitchen phone"}` {
				t.Errorf("body %s", body)
			}
		}
		writeData(w, http.StatusOK, App{ID: "app_1", Label: "Kitchen phone"})
	}))
	defer server.Close()
	client := New(server.URL, config.Credential{AccessToken: "token"}, nil)
	renamed, err := client.RenameApp(context.Background(), "app_1", "Kitchen phone")
	got, getErr := client.GetApp(context.Background(), "app_1")
	if err != nil || getErr != nil || renamed.Label != "Kitchen phone" || got.Label != "Kitchen phone" {
		t.Fatalf("rename = %+v %v, get = %+v %v", renamed, err, got, getErr)
	}
}
