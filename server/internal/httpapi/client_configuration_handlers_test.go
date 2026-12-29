package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

func TestClientConfigurationPublishesDashboardURLs(t *testing.T) {
	cfg := config.Default()
	cfg.LocalAccessBaseDomain = "local.example.test"
	cfg.RuntimeBaseDomain = "runtime.example.test"
	cfg.ReleaseBaseURL = "https://get.example.test"
	cfg.HTTP.BrowserLoginOrigin = "https://console.example.test"
	cfg.CLIAuth.VerificationURL = "https://dashboard.paperboat.test/cli/authorize"
	cfg.CLIAuth.MachinesURL = "https://console.paperboat.test/machines/add"
	request := httptest.NewRequest(http.MethodGet, "/v1/client-configuration", nil)
	recorder := httptest.NewRecorder()

	clientConfiguration(Options{Config: cfg, Features: []string{"mail"}, PushPublicKey: "BKey"}).ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var response struct {
		Data clientConfigurationResponse `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(response.Data.Features, []string{"mail"}) {
		t.Fatalf("features=%q", response.Data.Features)
	}
	if response.Data.SharedFileMaxBytes != cfg.Tunnel.SharedFileMaxBytes || response.Data.SharedFileMaxBytes == 0 {
		t.Fatalf("shared_file_max_bytes=%d", response.Data.SharedFileMaxBytes)
	}
	if response.Data.PushPublicKey != "BKey" {
		t.Fatalf("push_public_key=%q", response.Data.PushPublicKey)
	}
	if response.Data.Version != "1" {
		t.Fatalf("version=%q", response.Data.Version)
	}
	if response.Data.CLIVerificationURL != cfg.CLIAuth.VerificationURL {
		t.Fatalf("cli_verification_url=%q", response.Data.CLIVerificationURL)
	}
	if response.Data.MachinesURL != cfg.CLIAuth.MachinesURL {
		t.Fatalf("machines_url=%q", response.Data.MachinesURL)
	}
}

func TestClientConfigurationPublishesConfiguredDomains(t *testing.T) {
	for _, base := range []string{"example.test", "alternate.test"} {
		t.Run(base, func(t *testing.T) {
			cfg := config.Default()
			cfg.HTTP.PublicBaseURL = "https://api." + base
			cfg.HTTP.BrowserLoginOrigin = "https://console." + base
			cfg.ReleaseBaseURL = "https://get." + base
			cfg.CLIAuth.VerificationURL = "https://console." + base + "/cli/authorize"
			cfg.CLIAuth.MachinesURL = "https://console." + base + "/machines"
			cfg.LocalAccessBaseDomain = "local." + base
			cfg.SSHEndings = []string{"box." + base}
			cfg.Tunnel.BaseDomain = "public." + base
			cfg.RuntimeBaseDomain = "runtime." + base
			cfg.Mail.SupportEmail = "abuse@mail." + base
			cfg.Mail.SMTPHost = "smtp." + base
			cfg.Mail.SiteURL = "https://www." + base
			cfg.Mail.PrivacyURL = "https://www." + base + "/legal/privacy/"
			w := httptest.NewRecorder()
			consent := &PurchaseConsent{Version: "2026-01-01", Text: "No refunds."}
			clientConfiguration(Options{Config: cfg, PurchaseConsent: consent}).ServeHTTP(w, httptest.NewRequest("GET", "/v1/client-configuration", nil))
			var response struct {
				Data map[string]any `json:"data"`
			}
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil {
				t.Fatalf("discovery status=%d", w.Code)
			}
			for field, want := range map[string]string{
				"issuer":                   "https://api." + base,
				"installer_base_url":       "https://get." + base,
				"installer_server_url":     "https://api." + base,
				"console_url":              "https://console." + base,
				"local_access_base_domain": "local." + base,
				"tunnel_base_domain":       "public." + base,
				"runtime_base_domain":      "runtime." + base,
				"support_email":            "abuse@mail." + base,
				"privacy_url":              "https://www." + base + "/legal/privacy/",
			} {
				if response.Data[field] != want {
					t.Errorf("%s=%q, want %q", field, response.Data[field], want)
				}
			}
			if endings, _ := json.Marshal(response.Data["ssh_endings"]); string(endings) != `["box.`+base+`","local.`+base+`"]` {
				t.Errorf("ssh_endings=%s", endings)
			}
			if c, _ := response.Data["purchase_consent"].(map[string]any); c["version"] != consent.Version || c["text"] != consent.Text {
				t.Errorf("purchase_consent=%v", response.Data["purchase_consent"])
			}
			cfg.ReleaseDirectory = "/releases" // the server that publishes the releases: pb is built for it
			w = httptest.NewRecorder()
			clientConfiguration(Options{Config: cfg}).ServeHTTP(w, httptest.NewRequest("GET", "/v1/client-configuration", nil))
			if w.Code != 200 || strings.Contains(w.Body.String(), "purchase_consent") || strings.Contains(w.Body.String(), "installer_server_url") {
				t.Errorf("without terms to sell under, on our own server: %d %s", w.Code, w.Body)
			}
		})
	}
}

func TestOnlyAServerWithItsOwnAccountsPublishesItsUsageStatisticsProject(t *testing.T) {
	a := config.Analytics{PostHogCaptureHost: "https://stats.example.test", PostHogCaptureKey: "phc_own"}
	if got := ownUsageStatistics([]string{"own_accounts"}, a); got == nil || got.Host != a.PostHogCaptureHost || got.Key != a.PostHogCaptureKey {
		t.Fatalf("own project = %+v", got)
	}
	if got := ownUsageStatistics([]string{"billing"}, a); got != nil {
		t.Fatalf("the hosted service publishes %+v", got)
	}
	if got := ownUsageStatistics([]string{"own_accounts"}, config.Analytics{}); got != nil {
		t.Fatalf("nothing connected publishes %+v", got)
	}
}

func TestPrivacyURLIsExactlyTheConfiguredSetting(t *testing.T) {
	cfg := config.Default()
	cfg.LocalAccessBaseDomain = "local.example.test"
	cfg.RuntimeBaseDomain = "runtime.example.test"
	cfg.ReleaseBaseURL = "https://get.example.test"
	cfg.HTTP.BrowserLoginOrigin = "https://console.example.test"
	cfg.Mail.SiteURL = "https://site.example.test"

	w := httptest.NewRecorder()
	clientConfiguration(Options{Config: cfg}).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/client-configuration", nil))
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "privacy_url") {
		t.Fatalf("site URL alone published privacy_url: %d %s", w.Code, w.Body.String())
	}

	cfg.Mail.PrivacyURL = "https://policies.example.test/legal/privacy"
	w = httptest.NewRecorder()
	clientConfiguration(Options{Config: cfg}).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/client-configuration", nil))
	var response struct {
		Data map[string]any `json:"data"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &response) != nil || response.Data["privacy_url"] != cfg.Mail.PrivacyURL {
		t.Fatalf("privacy_url=%v status=%d", response.Data["privacy_url"], w.Code)
	}
}

func TestClientConfigurationRejectsMissingOrInvalidDeployment(t *testing.T) {
	for name, mutate := range map[string]func(*config.Config){
		"missing local domain":    func(c *config.Config) { c.LocalAccessBaseDomain = "" },
		"invalid local domain":    func(c *config.Config) { c.LocalAccessBaseDomain = "https://local.example.test" },
		"unsafe ssh ending":       func(c *config.Config) { c.SSHEndings = []string{"com"} },
		"missing installer":       func(c *config.Config) { c.ReleaseBaseURL = "" },
		"credential in installer": func(c *config.Config) { c.ReleaseBaseURL = "https://private:secret@get.example.test" },
		"invalid tunnel domain":   func(c *config.Config) { c.Tunnel.BaseDomain = "*.public.example.test" },
	} {
		t.Run(name, func(t *testing.T) {
			c := config.Default()
			c.LocalAccessBaseDomain = "local.example.test"
			c.RuntimeBaseDomain = "runtime.example.test"
			c.ReleaseBaseURL = "https://get.example.test"
			c.HTTP.BrowserLoginOrigin = "https://console.example.test"
			mutate(&c)
			w := httptest.NewRecorder()
			clientConfiguration(Options{Config: c}).ServeHTTP(w, httptest.NewRequest("GET", "/v1/client-configuration", nil))
			var response ErrorResponse
			if json.Unmarshal(w.Body.Bytes(), &response) != nil || w.Code != 503 || response.Error.Code != "client_configuration_unavailable" {
				t.Fatalf("status=%d code=%s", w.Code, response.Error.Code)
			}
		})
	}
}
