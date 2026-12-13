package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile/atomicfiletest"
)

// The host-local sender exists only when both injected variables are set and agree with a loopback
// endpoint and an owner-only token of at least 32 whitespace-free characters; every half-set or
// off-loopback combination is refused and yields no sender.
func TestCovR2MainLocalFileTransferSenderFromEnvironment(t *testing.T) {
	const endpointEnv = "PAPERBOAT_FILE_TRANSFER_STAGING_ENDPOINT"
	const tokenEnv = "PAPERBOAT_RUNTIME_AGENT_TOKEN_FILE"
	const validEndpoint = "http://127.0.0.1:48123/v1/local-file-transfers"

	ownerTokenFile := func(t *testing.T, content string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "token")
		atomicfiletest.WriteOwnerAndSystemOnly(t, path, []byte(content))
		return path
	}
	accessibleTokenFile := func(t *testing.T, content string) string {
		t.Helper()
		path := ownerTokenFile(t, content)
		atomicfiletest.MakeAccessible(t, path)
		return path
	}

	validToken := strings.Repeat("k7", 16) // exactly the 32-character floor
	cases := []struct {
		name      string
		setup     func(t *testing.T) (endpoint, tokenPath string)
		wantErr   string // substring of the refusal; "" means success
		wantToken string
	}{
		{
			name: "both unset falls back to no sender",
			setup: func(t *testing.T) (string, string) {
				return "", ""
			},
		},
		{
			name: "loopback endpoint and owner-only token",
			setup: func(t *testing.T) (string, string) {
				return validEndpoint, ownerTokenFile(t, validToken+"\n")
			},
			wantToken: validToken,
		},
		{
			name: "endpoint without token path",
			setup: func(t *testing.T) (string, string) {
				return validEndpoint, ""
			},
			wantErr: "environment is invalid",
		},
		{
			name: "token path without endpoint",
			setup: func(t *testing.T) (string, string) {
				return "", ownerTokenFile(t, validToken)
			},
			wantErr: "environment is invalid",
		},
		{
			name: "relative token path",
			setup: func(t *testing.T) (string, string) {
				return validEndpoint, "relative-token"
			},
			wantErr: "environment is invalid",
		},
		{
			name: "https endpoint",
			setup: func(t *testing.T) (string, string) {
				return "https://127.0.0.1:48123/v1/local-file-transfers", ownerTokenFile(t, validToken)
			},
			wantErr: "endpoint is invalid",
		},
		{
			name: "wrong path",
			setup: func(t *testing.T) (string, string) {
				return "http://127.0.0.1:48123/v1/file-transfers", ownerTokenFile(t, validToken)
			},
			wantErr: "endpoint is invalid",
		},
		{
			name: "query in endpoint",
			setup: func(t *testing.T) (string, string) {
				return validEndpoint + "?download=1", ownerTokenFile(t, validToken)
			},
			wantErr: "endpoint is invalid",
		},
		{
			name: "userinfo in endpoint",
			setup: func(t *testing.T) (string, string) {
				return "http://user@127.0.0.1:48123/v1/local-file-transfers", ownerTokenFile(t, validToken)
			},
			wantErr: "endpoint is invalid",
		},
		{
			name: "non-loopback address",
			setup: func(t *testing.T) (string, string) {
				return "http://192.0.2.10:48123/v1/local-file-transfers", ownerTokenFile(t, validToken)
			},
			wantErr: "endpoint is not loopback",
		},
		{
			name: "hostname instead of a loopback IP",
			setup: func(t *testing.T) (string, string) {
				return "http://localhost:48123/v1/local-file-transfers", ownerTokenFile(t, validToken)
			},
			wantErr: "endpoint is not loopback",
		},
		{
			name: "missing port",
			setup: func(t *testing.T) (string, string) {
				return "http://127.0.0.1/v1/local-file-transfers", ownerTokenFile(t, validToken)
			},
			wantErr: "endpoint is not loopback",
		},
		{
			name: "token file readable by others",
			setup: func(t *testing.T) (string, string) {
				return validEndpoint, accessibleTokenFile(t, validToken)
			},
			wantErr: "read Paperboat host-local file transfer token",
		},
		{
			name: "missing token file",
			setup: func(t *testing.T) (string, string) {
				return validEndpoint, filepath.Join(t.TempDir(), "missing-token")
			},
			wantErr: "read Paperboat host-local file transfer token",
		},
		{
			name: "short token",
			setup: func(t *testing.T) (string, string) {
				return validEndpoint, ownerTokenFile(t, "tiny")
			},
			wantErr: "token is invalid",
		},
		{
			name: "token with whitespace inside",
			setup: func(t *testing.T) (string, string) {
				return validEndpoint, ownerTokenFile(t, strings.Repeat("a", 20)+" "+strings.Repeat("b", 20))
			},
			wantErr: "token is invalid",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			endpoint, tokenPath := tc.setup(t)
			t.Setenv(endpointEnv, endpoint)
			t.Setenv(tokenEnv, tokenPath)
			sender, err := localFileTransferSenderFromEnvironment()
			if tc.wantErr != "" {
				if sender != nil {
					t.Fatalf("sender=%+v, want nil (endpoint=%q tokenPath=%q)", sender, endpoint, tokenPath)
				}
			}
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err=%v, want a refusal containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("err=%v, want success", err)
			}
			if tc.wantToken == "" {
				if sender != nil {
					t.Fatalf("sender=%+v, want the (nil, nil) fallback", sender)
				}
				return
			}
			if sender == nil {
				t.Fatal("sender=nil, want the local sender")
			}
			if sender.Endpoint != validEndpoint {
				t.Fatalf("endpoint=%q, want %q exactly as injected", sender.Endpoint, validEndpoint)
			}
			if sender.Token != tc.wantToken {
				t.Fatalf("token=%q, want the trimmed file content %q", sender.Token, tc.wantToken)
			}
		})
	}
}
