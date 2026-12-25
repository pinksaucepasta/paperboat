package localapi

import "testing"

// Update matrix S11: an update commits on a daemon that is offline only (server unreachable or no network at all);
// any other item, alone or beside it, still counts as broken.
func TestSnapshotOfflineOnly(t *testing.T) {
	for name, c := range map[string]struct {
		codes []string
		want  bool
	}{
		"server unreachable": {[]string{"control_plane_unavailable"}, true},
		"maintenance":        {[]string{"maintenance"}, true},
		"network down":       {[]string{"network_down"}, true},
		"healthy":            {nil, false},
		"local failure":      {[]string{"local_access_unavailable"}, false},
		"offline and broken": {[]string{"network_down", "local_access_unavailable"}, false},
	} {
		var s Snapshot
		for _, code := range c.codes {
			s.Health = append(s.Health, HealthItem{Code: code})
		}
		if got := s.OfflineOnly(); got != c.want {
			t.Errorf("%s: OfflineOnly = %v, want %v", name, got, c.want)
		}
	}
}
