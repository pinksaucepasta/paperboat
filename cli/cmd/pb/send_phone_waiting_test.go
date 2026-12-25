package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

func TestFilesThatWaitForAPhoneAreWaitingSends(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/team-inbox/requests" {
			_, _ = fmt.Fprint(w, `{"data":{"requests":[],"pagination":{"limit":200,"offset":0,"total":0,"next_offset":null}}}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"data":{"items":[{"id":"machine_2","alias":"Pixel","phone":{"waiting":[{"id":"delivery_1","machine_id":"mch_n","machine_name":"nas","file_count":3,"total_bytes":9,"expires_at":"2099-01-01T00:00:00Z"}]}}],"pagination":{"limit":200,"offset":0,"total":1,"next_offset":null}}}`)
	}))
	defer server.Close()
	client := api.New(server.URL, config.Credential{AccessToken: "token", TokenType: "Bearer"}, server.Client())
	sends, err := waitingSends(context.Background(), client, "acct_me")
	if err != nil || len(sends) != 1 || sends[0].RequestID != "delivery_1" || sends[0].DestinationMachineName != "Pixel" || sends[0].FileCount != 3 {
		t.Fatalf("waiting = %+v, %v", sends, err)
	}
	if words := waitingWords(sends[0], "mch_n"); !strings.Contains(words, "this machine") || !strings.Contains(words, "open Paperboat on Pixel") {
		t.Fatalf("words = %q", words)
	}
	if send, err := waitingPhoneSend(context.Background(), client, "delivery_1"); err != nil || send == nil || send.PhoneID != "machine_2" {
		t.Fatalf("send = %+v, %v", send, err)
	}
	if send, err := waitingPhoneSend(context.Background(), client, "request_1"); err != nil || send != nil {
		t.Fatalf("another send = %+v, %v", send, err)
	}
}
