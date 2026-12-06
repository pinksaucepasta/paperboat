package main

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/prompt"
	"github.com/spf13/cobra"
)

func TestTunnelCreateMissingNamePromptsBeforeNetwork(t *testing.T) {
	deps := defaultPreviewDependencies()
	deps.isTerminal = func(*cobra.Command) bool { return true }
	accepted := false
	sentinel := errors.New("network boundary reached")
	type contextKeyType struct{}
	contextKey := contextKeyType{}
	ctx := withTunnelDependencies(context.WithValue(context.Background(), contextKey, "preferences-context"), func(tunnel *tunnelDependencies) {
		tunnel.client = func(*cobra.Command) (*api.Client, error) {
			if !accepted {
				t.Fatal("network started before accepting name")
			}
			return nil, sentinel
		}
		tunnel.promptName = func(options prompt.TextOptions) (string, error) {
			if options.Context.Value(contextKey) != "preferences-context" || options.Output == nil || options.Validate(".bad") == nil || options.Validate("my-app") != nil {
				t.Fatal("name prompt omitted context or validation")
			}
			accepted = true
			return "my-app", nil
		}
	})
	command := tunnelCreateCommand()
	command.SetOut(io.Discard)
	command.SetErr(io.Discard)
	command.SetArgs([]string{"--port", "3000"})
	if err := command.ExecuteContext(context.WithValue(ctx, previewDependenciesKey{}, deps)); !errors.Is(err, sentinel) {
		t.Fatalf("accepted name did not reach real workflow: %v", err)
	}
}
func TestTunnelCreateMissingNameCancelAndAutomation(t *testing.T) {
	deps := defaultPreviewDependencies()
	deps.isTerminal = func(*cobra.Command) bool { return true }
	calls := 0
	base := withTunnelDependencies(t.Context(), func(tunnel *tunnelDependencies) {
		tunnel.client = func(*cobra.Command) (*api.Client, error) {
			t.Fatal("canceled/invalid invocation reached network")
			return nil, nil
		}
		tunnel.promptName = func(prompt.TextOptions) (string, error) { calls++; return "", prompt.ErrCanceled }
	})
	command := tunnelCreateCommand()
	command.SetOut(io.Discard)
	command.SetErr(io.Discard)
	command.SetArgs([]string{"--port", "3000"})
	if err := command.ExecuteContext(context.WithValue(base, previewDependenciesKey{}, deps)); err != nil {
		t.Fatalf("cancel was not clean: %v", err)
	}
	if calls != 1 {
		t.Fatal("missing interactive name prompt")
	}
	for _, test := range []struct {
		terminal bool
		args     []string
	}{{true, []string{"one", "two", "--port", "3000"}}} {
		deps.isTerminal = func(*cobra.Command) bool { return test.terminal }
		command := tunnelCreateCommand()
		command.SetOut(io.Discard)
		command.SetErr(io.Discard)
		command.SetArgs(test.args)
		if err := command.ExecuteContext(context.WithValue(base, previewDependenciesKey{}, deps)); !errors.Is(err, errUsage) {
			t.Fatalf("missing typed usage error: %v", err)
		}
	}
	if calls != 1 {
		t.Fatal("automation unexpectedly prompted")
	}
}

// Without a name a script gets a generated one and goes on, as ngrok does; it is never prompted.
func TestTunnelCreateWithoutNameGeneratesOneForAutomation(t *testing.T) {
	sentinel := errors.New("reached the network")
	for _, name := range []string{generatedTunnelName(), generatedTunnelName()} {
		if err := validateTunnelCreateName(name); err != nil || !strings.HasPrefix(name, "tunnel-") {
			t.Fatalf("generated name %q: %v", name, err)
		}
	}
	for _, test := range []struct {
		terminal bool
		args     []string
	}{{false, []string{"--port", "3000"}}, {true, []string{"--port", "3000", "--json"}}} {
		deps := defaultPreviewDependencies()
		deps.isTerminal = func(*cobra.Command) bool { return test.terminal }
		base := withTunnelDependencies(t.Context(), func(tunnel *tunnelDependencies) {
			tunnel.client = func(*cobra.Command) (*api.Client, error) { return nil, sentinel }
			tunnel.promptName = func(prompt.TextOptions) (string, error) { t.Fatal("automation was prompted"); return "", nil }
		})
		command := tunnelCreateCommand()
		command.SetOut(io.Discard)
		command.SetErr(io.Discard)
		command.SetArgs(test.args)
		if err := command.ExecuteContext(context.WithValue(base, previewDependenciesKey{}, deps)); !errors.Is(err, sentinel) {
			t.Fatalf("%v: err = %v, want the generated name to reach the network", test.args, err)
		}
	}
}

// C279: a bad name or a malformed --from is the user's typo: it must print the short reason as a
// usage error, never the generic "could not finish" text with a support reference.
func TestTunnelCreateLocalMistakesAreShortUsageErrors(t *testing.T) {
	for name, args := range map[string][]string{
		"bad name":      {".bad", "--port", "3000"},
		"no origin":     {"my-app"},
		"both origins":  {"my-app", "--port", "3000", "--from", "http://127.0.0.1:3000"},
		"bad scheme":    {"my-app", "--from", "ftp://127.0.0.1:21"},
		"no scheme":     {"my-app", "--from", "127.0.0.1:3000"},
		"bad port":      {"my-app", "--port", "70000"},
		"zero duration": {"my-app", "--port", "3000", "--duration", "0s"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := withTunnelDependencies(t.Context(), func(tunnel *tunnelDependencies) {
				tunnel.client = func(*cobra.Command) (*api.Client, error) {
					t.Fatal("local mistake reached the network")
					return nil, nil
				}
			})
			command := tunnelCreateCommand()
			command.SetOut(io.Discard)
			command.SetErr(io.Discard)
			command.SetArgs(args)
			err := command.ExecuteContext(context.WithValue(ctx, previewDependenciesKey{}, defaultPreviewDependencies()))
			if err == nil || classifyCommandFailure(err).kind != commandUsage {
				t.Fatalf("error %v is not a usage error", err)
			}
			public := classifyCLIJSONError(err)
			if public.Code != "invalid_invocation" || public.Message != userFacingError(err) || strings.Contains(public.Message, "could not finish") || strings.Contains(public.Message, "upport") {
				t.Fatalf("presentation = %#v", public)
			}
		})
	}
}
