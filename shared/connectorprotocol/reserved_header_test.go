package connectorprotocol

import "testing"

func TestReservedHeader(t *testing.T) {
	for name, want := range map[string]bool{
		"Paperboat-User-Email": true, "paperboat_user_email": true, "PAPERBOAT.User-Email": true, "Paperboat-": true,
		"X-Paperboat-Request-Id": false, "Paperboats-User": false, "Paperboat": false, "Authorization": false, "": false,
	} {
		if ReservedHeader(name) != want {
			t.Errorf("ReservedHeader(%q) = %v", name, !want)
		}
	}
}
