package windowsopenssh

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestQualificationReportJSONContainsOnlySafeEvidence(t *testing.T) {
	report := QualificationReport{Identity: "DOMAIN\\user", Port: 38222, Authenticated: true, Exec: true, ExitStatus: true, PTY: true, SCPUpload: true, SCPDownload: true, SFTPUpload: true, SFTPDownload: true, Restored: true, TemporaryStateRemoved: true}
	body, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(body, []byte("private")) || bytes.Contains(body, []byte("secret")) {
		t.Fatalf("unsafe qualification evidence: %s", body)
	}
}
