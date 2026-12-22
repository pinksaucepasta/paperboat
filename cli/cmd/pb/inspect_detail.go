package main

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pinksaucepasta/paperboat/cli/internal/systemenv"
)

// captureText is one capture as a person reads it: what was asked, what the service answered, both in full.
func captureText(record inspectorCapture) string {
	var out strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&out, format+"\n", args...) }
	line("%s %s", record.Method, publicCaptureURL(record))
	line("%s · %s%s", captureResult(record), localStart(record), inspectorReplayMarker(record.ReplayOf))
	if !record.FinishedAt.IsZero() && !record.StartedAt.IsZero() {
		took := "Took " + record.FinishedAt.Sub(record.StartedAt).Round(time.Millisecond).String()
		if record.RespondedAt != nil {
			took += ", first answer after " + record.RespondedAt.Sub(record.StartedAt).Round(time.Millisecond).String()
		}
		line("%s", took)
	}
	if record.Cut {
		line("The answer was still running: this is what had arrived by then")
	}
	line("Capture: %s (%s)", record.ID, record.State)
	if record.ReplayIneligible != "" {
		line("Can't replay: %s", record.ReplayIneligible)
	}
	part := func(title string, headers map[string][]string, body, encoding, state string, size int64) {
		line("\n%s", title)
		for _, name := range slices.Sorted(maps.Keys(headers)) {
			for _, value := range headers[name] {
				line("  %s: %s", name, value)
			}
		}
		switch {
		case body == "" && state == "complete":
			line("\n  No body")
		case body == "":
			line("\n  Body not captured (%s)", state)
		case encoding == "base64":
			line("\n  Binary body, %d bytes; --json has it in base64", size)
		default:
			line("\n%s", body)
			if state == "truncated" {
				line("… %d bytes in all; only the start was kept", size)
			}
		}
	}
	part("Request", record.RequestHeaders, record.RequestBody, record.RequestBodyEnc, record.RequestBodyState, record.RequestBytes)
	if record.ResponseStatus != 0 {
		part("Response", record.ResponseHeaders, record.ResponseBody, record.ResponseBodyEnc, record.ResponseBodyState, record.ResponseBytes)
	}
	return printable(strings.TrimRight(out.String(), "\n"))
}

// parseByteSize reads a size such as 500, 100KB (1000 each) or 2MiB (1024 each).
func parseByteSize(value string) (int64, error) {
	number, factor := strings.ToUpper(strings.TrimSpace(value)), int64(1)
	for _, unit := range []struct {
		suffix string
		factor int64
	}{{"KIB", 1 << 10}, {"MIB", 1 << 20}, {"GIB", 1 << 30}, {"KB", 1e3}, {"MB", 1e6}, {"GB", 1e9}, {"B", 1}} {
		if rest, ok := strings.CutSuffix(number, unit.suffix); ok {
			number, factor = strings.TrimSpace(rest), unit.factor
			break
		}
	}
	size, err := strconv.ParseInt(number, 10, 64)
	if err != nil || size < 0 || size > 1<<40/factor {
		return 0, fmt.Errorf("invalid size %q", value)
	}
	return size * factor, nil
}

// printable drops the control characters a visitor could use to drive the reader's terminal.
func printable(text string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\n' && r != '\t' || r >= 0x7f && r < 0xa0 {
			return -1
		}
		return r
	}, text)
}

func captureResult(record inspectorCapture) string {
	if record.ResponseStatus != 0 {
		return fmt.Sprint(record.ResponseStatus)
	}
	switch record.ErrorCode {
	case "origin_refused":
		return "Failed: nothing answers on the service's address"
	case "origin_timeout":
		return "Failed: the service did not answer in time"
	case "origin_tls":
		return "Failed: the service's certificate was not accepted"
	case "origin_certificate_changed":
		return "Failed: the service's certificate changed"
	case "origin_unreachable":
		return "Failed: the service can't be reached"
	case "opaque_native_connection":
		return "Private connection, end-to-end encrypted: only that it happened is recorded"
	}
	return "Failed"
}

// publicCaptureURL is the address the visitor used: the machine sees plain HTTP, the edge says what it was.
func publicCaptureURL(record inspectorCapture) string {
	parsed, err := url.Parse(record.URL)
	if err != nil || parsed.Host == "" {
		return record.URL
	}
	header := func(name string) string {
		if values := record.RequestHeaders[name]; len(values) > 0 {
			return values[0]
		}
		return ""
	}
	if proto := header("X-Forwarded-Proto"); proto == "https" || proto == "http" {
		parsed.Scheme = proto
	}
	if host := header("X-Forwarded-Host"); host != "" {
		parsed.Host = host
	}
	return parsed.String()
}

// captureCurl is a command that sends the captured request again from any machine, through the public address.
func captureCurl(record inspectorCapture) (string, error) {
	switch {
	case record.RequestBodyEnc == "base64":
		return "", errors.New("this request has a binary body, which a curl command can't carry; use replay")
	case record.RequestBodyState == "truncated" || record.RequestBody == "" && record.RequestBytes > 0:
		return "", errors.New("the request body was not kept in full, so a curl command would send something else")
	}
	quote := systemenv.ShellQuote
	parts := []string{"curl"}
	if record.Method != "GET" || record.RequestBody != "" {
		parts = append(parts, "-X "+quote(record.Method))
	}
	parts = append(parts, quote(publicCaptureURL(record)))
	for _, name := range slices.Sorted(maps.Keys(record.RequestHeaders)) {
		if !curlHeader(name) {
			continue
		}
		for _, value := range record.RequestHeaders[name] {
			parts = append(parts, "-H "+quote(name+": "+value))
		}
	}
	if record.RequestBody != "" {
		parts = append(parts, "--data-raw "+quote(record.RequestBody))
	}
	return strings.Join(parts, " \\\n  "), nil
}

// curlHeader leaves out what curl writes itself and what the edge added on the way in.
func curlHeader(name string) bool {
	lower := strings.ToLower(name)
	switch lower {
	case "host", "content-length", "connection", "accept-encoding", "transfer-encoding", "forwarded", "x-real-ip":
		return false
	}
	return !strings.HasPrefix(lower, "x-forwarded-") && !strings.HasPrefix(lower, "x-paperboat-") && !strings.HasPrefix(lower, "paperboat-")
}

func replayEditFlags(command *cobra.Command) {
	command.Flags().StringP("request", "X", "", "send it with another method")
	command.Flags().String("path", "", "send it to another path of the same service, with its query")
	command.Flags().StringArrayP("header", "H", nil, `set a header as "Name: value", or remove it with "Name:" (repeatable)`)
	command.Flags().StringP("data", "d", "", "send another body, or the content of a file with @file")
}

// readReplayEdit returns the changes to the captured request, or nil when it is sent as it was.
func readReplayEdit(command *cobra.Command) (map[string]any, error) {
	edit := map[string]any{}
	if method, _ := command.Flags().GetString("request"); method != "" {
		edit["method"] = method
	}
	if path, _ := command.Flags().GetString("path"); path != "" {
		if !strings.HasPrefix(path, "/") {
			return nil, usageError{err: errors.New("path must start with /"), publicMessage: "--path is a path of the same service and starts with /, for example --path '/hooks?try=2'"}
		}
		edit["path"] = path
	}
	if lines, _ := command.Flags().GetStringArray("header"); len(lines) > 0 {
		headers := map[string][]string{}
		for _, line := range lines {
			name, value, found := strings.Cut(line, ":")
			name, value = strings.TrimSpace(name), strings.TrimSpace(value)
			if !found || name == "" {
				return nil, usageError{err: errors.New("header is invalid"), publicMessage: `--header needs "Name: value", or "Name:" to remove it`}
			}
			if value == "" {
				headers[name] = []string{}
			} else {
				headers[name] = append(headers[name], value)
			}
		}
		edit["headers"] = headers
	}
	if command.Flags().Changed("data") {
		data, _ := command.Flags().GetString("data")
		if file, ok := strings.CutPrefix(data, "@"); ok {
			content, err := os.ReadFile(file)
			if err != nil {
				return nil, fmt.Errorf("read the request body: %w", err)
			}
			data = string(content)
		}
		if len(data) > maximumReplayEditBody {
			return nil, usageError{err: errors.New("body is too large"), publicMessage: "--data can be at most 48 KB"}
		}
		if data != strings.ToValidUTF8(data, "") {
			return nil, usageError{err: errors.New("body is not text"), publicMessage: "--data must be text"}
		}
		edit["body"] = data
	}
	if len(edit) == 0 {
		return nil, nil
	}
	return edit, nil
}

// maximumReplayEditBody leaves room for the rest of an inspector request (64 KiB in all).
const maximumReplayEditBody = 48 << 10
