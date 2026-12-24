package contracttest

import (
	"os"
	"strings"
	"testing"
)

// Documents received from the control plane are decoded tolerantly: none of these server-response
// decoders may reject unknown fields again (local state files and local IPC stay strict).
func TestServerResponseDecodersDoNotRejectUnknownFields(t *testing.T) {
	for _, path := range []string{
		"../hostruntime/machinecontrol/source.go",
		"../hostruntime/enrollment/client.go",
		"../hostruntime/tunnellease/attachment_validate.go",
		"../hostruntime/tunnellease/readiness_observer.go",
		"../hostruntime/tunnellease/accessor_discovery.go",
		"../hostruntime/tunnellease/private_access.go",
		"../hostruntime/peeridentity/enroll.go",
	} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "DisallowUnknownFields") {
			t.Errorf("%s rejects unknown fields in a server response; use wirejson so a newer server never breaks this client", path)
		}
	}
}
