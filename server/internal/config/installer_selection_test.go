package config

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/buildinfo"
)

func TestInstallLinesNameEveryServerButTheOneThatPublishesTheReleases(t *testing.T) {
	saved := buildinfo.Version
	t.Cleanup(func() { buildinfo.Version = saved })
	for _, c := range []struct{ build, address, releases, server, version string }{
		{"2026.12.24.1", "https://api.boat.example.test/", "", "https://api.boat.example.test", "2026.12.24.1"},
		{"development", "https://api.boat.example.test", "", "https://api.boat.example.test", ""},
		{"2026.12.24.1", "https://api.example.test", "/srv/releases/current", "", ""},
		{"2026.12.24.1", "http://127.0.0.1:8080", "", "", ""}, // the installer refuses it
	} {
		buildinfo.Version = c.build
		cfg := Default()
		cfg.HTTP.PublicBaseURL, cfg.ReleaseDirectory = c.address, c.releases
		if server, version := cfg.InstallerSelection(); server != c.server || version != c.version {
			t.Errorf("%+v: %q %q", c, server, version)
		}
	}
}
