//go:build darwin || linux

package main

import (
	"bytes"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

func TestWhoisCommand(t *testing.T) {
	socket := filepath.Join(commandRuntimeTestRoot(t), "api.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		who := `{}`
		switch r.URL.RequestURI() {
		case "/v1/whois?address=127.0.0.1%3A9&network=udp":
			who = `{"token":"nightly"}`
		case "/v1/whois?address=127.0.0.1%3A52144&network=tcp":
			who = `{"user_id":"usr_1","email":"ada@example.test","name":"Ada"}`
		}
		w.Header().Set("X-Paperboat-Protocol", localapi.ProtocolV1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(who))
	}))
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	ctx := withHostDependencies(t.Context(), func(d *hostDependencies) {
		d.daemonPaths = func() (localapi.Paths, error) { return localapi.Paths{SocketPath: socket}, nil }
	})
	for _, test := range []struct {
		args   []string
		want   string
		failed string
	}{
		{args: []string{"127.0.0.1:52144"}, want: "Email:   ada@example.test\nName:    \"Ada\"\nUser ID: usr_1\n"},
		{args: []string{"127.0.0.1:52144", "--json"}, want: `{"user_id":"usr_1","email":"ada@example.test","name":"Ada"}` + "\n"},
		{args: []string{"127.0.0.1:9", "--udp"}, want: "Token:   \"nightly\"\n"},
		{args: []string{"127.0.0.1:9"}, failed: "no open Paperboat connection"},
		{args: []string{"127.100.128.2:18096"}, failed: "pb service ls"},
		{args: []string{"localhost"}, failed: "address and port"},
	} {
		command, output := whoisCommand(), &bytes.Buffer{}
		command.SetContext(ctx)
		command.SetOut(output)
		command.SetErr(output)
		command.SetArgs(test.args)
		command.SilenceUsage, command.SilenceErrors = true, true
		err := command.Execute()
		if test.failed != "" {
			if err == nil || !strings.Contains(userFacingError(err), test.failed) {
				t.Errorf("%v: shown %q", test.args, userFacingError(err))
			}
		} else if err != nil || output.String() != test.want {
			t.Errorf("%v: %q, %v", test.args, output, err)
		}
	}
}
