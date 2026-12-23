package contracttest

import (
	"bufio"
	"encoding/json"
	"os"
	"testing"
)

func TestTunnelV1HostOwnership(t *testing.T) {
	fixtures, err := os.Open("../../../shared/testdata/contracts/tunnel-v1/fixtures/resources.ndjson")
	if err != nil {
		t.Fatal(err)
	}
	defer fixtures.Close()

	seenLease, seenConnector := false, false
	scanner := bufio.NewScanner(fixtures)
	for scanner.Scan() {
		var vector struct {
			Case     string         `json:"case"`
			Valid    bool           `json:"valid"`
			Resource map[string]any `json:"resource"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &vector); err != nil {
			t.Fatal(err)
		}
		if !vector.Valid {
			continue
		}
		if hasForbiddenCredentialKey(vector.Resource) {
			t.Fatalf("%s: readable resource exposes reusable credential material", vector.Case)
		}
		switch vector.Resource["kind"] {
		case "tunnel":
			lease, temporary := vector.Resource["lease"].(map[string]any)
			seenLease = seenLease || temporary
			if temporary && (vector.Resource["created_by_host_id"] == "" || lease["owner_session_id"] == "") {
				t.Fatalf("%s: a temporary tunnel must name the machine and session that renew it", vector.Case)
			}
		case "connector":
			seenConnector = true
			if vector.Resource["id"] == vector.Resource["tunnel_id"] || vector.Resource["credential_reference"] == "" {
				t.Fatalf("%s: connector session must remain replaceable and reference-only", vector.Case)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if !seenLease || !seenConnector {
		t.Fatalf("missing host-owned vectors: temporary tunnel=%t connector=%t", seenLease, seenConnector)
	}
}

func hasForbiddenCredentialKey(value any) bool {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			switch key {
			case "token", "secret", "private_key", "authorization":
				return true
			}
			if hasForbiddenCredentialKey(child) {
				return true
			}
		}
	case []any:
		for _, child := range typed {
			if hasForbiddenCredentialKey(child) {
				return true
			}
		}
	}
	return false
}
