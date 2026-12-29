package httpapi

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/abusereports"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorauth"
	"github.com/pinksaucepasta/paperboat/shared/serverfeature"
)

func TestAbuseReportRoutesOnlyOnHostedServer(t *testing.T) {
	cases := []struct {
		name     string
		service  *abusereports.Service
		features []string
		present  bool
	}{
		{name: "hosted", service: abusereports.New(nil), present: true},
		{name: "self-hosted with own_accounts", service: abusereports.New(nil), features: []string{serverfeature.OwnAccounts}, present: false},
		{name: "self-hosted without service", service: nil, features: []string{serverfeature.OwnAccounts}, present: false},
		{name: "without service", service: nil, present: false},
	}
	routes := []struct {
		method, path, body string
		wantPresent        int
	}{
		{method: http.MethodPost, path: "/v1/abuse-reports", body: "{invalid", wantPresent: http.StatusBadRequest},
		{method: http.MethodGet, path: "/v1/admin/abuse-reports", wantPresent: http.StatusUnauthorized},
		{method: http.MethodPost, path: "/v1/admin/abuse-reports/abuse_1/triage", body: `{"status":"dismissed"}`, wantPresent: http.StatusUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			router := NewRouter(Options{
				Config:       config.Default(),
				Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
				OperatorAuth: &operatorauth.Service{},
				AbuseReports: tc.service,
				Features:     tc.features,
			})
			for _, route := range routes {
				req := httptest.NewRequest(route.method, route.path, strings.NewReader(route.body))
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				var env struct {
					Error struct {
						Code string `json:"code"`
					} `json:"error"`
				}
				_ = json.Unmarshal(rec.Body.Bytes(), &env)
				if tc.present {
					if rec.Code != route.wantPresent || env.Error.Code == serverfeature.MissingCode {
						t.Errorf("%s %s: status=%d code=%q, want %d", route.method, route.path, rec.Code, env.Error.Code, route.wantPresent)
					}
					continue
				}
				if rec.Code != http.StatusNotFound || env.Error.Code != serverfeature.MissingCode {
					t.Errorf("%s %s: status=%d code=%q, want 404 %q", route.method, route.path, rec.Code, env.Error.Code, serverfeature.MissingCode)
				}
			}
		})
	}
}
