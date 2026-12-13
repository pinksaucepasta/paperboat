//go:build darwin

package hostservice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

type pmsetBaseline struct {
	Schema string         `json:"schema"`
	Values map[string]int `json:"values"`
}

// baselineSchema tags the saved pmset values; the file lives in paperboatd's root-owned 0700 root/ directory.
const baselineSchema = "paperboat.power-baseline/v1"

type platformApplier struct{ baselinePath string }

func NewPlatformApplier(baselinePath string) Applier {
	return &platformApplier{baselinePath: baselinePath}
}

func (a *platformApplier) Apply(ctx context.Context, mode string) error {
	if mode == KeepAwake {
		if err := a.captureBaseline(ctx); err != nil {
			return err
		}
		if err := fixedCommand(ctx, "/usr/bin/pmset", "-a", "disablesleep", "1"); err != nil {
			return err
		}
		values, err := readPMSet(ctx)
		if err == nil && allValues(values, 1) {
			return nil
		}
		// macOS 26 and later apply `disablesleep` but no longer report it in
		// `pmset -g custom`. Verify against the live power state instead.
		live, liveErr := readPMSetLive(ctx)
		if liveErr != nil || live != 1 {
			return errors.New("pmset did not apply keep_awake")
		}
		return nil
	}
	baseline, err := a.loadBaseline()
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, item := range []struct{ source, flag string }{{"Battery Power", "-b"}, {"AC Power", "-c"}, {"UPS Power", "-u"}} {
		value, ok := baseline.Values[item.source]
		if !ok {
			continue
		}
		if err := fixedCommand(ctx, "/usr/bin/pmset", item.flag, "disablesleep", strconv.Itoa(value)); err != nil {
			return err
		}
	}
	values, err := readPMSet(ctx)
	if err != nil {
		return err
	}
	if !baselineRestored(baseline.Values, values, func() (int, error) { return readPMSetLive(ctx) }) {
		return errors.New("pmset baseline restoration failed")
	}
	return os.Remove(a.baselinePath)
}

// baselineRestored reports whether `pmset -g custom` shows want for every power source or, as for keep_awake, on
// macOS 26 and later (which apply `disablesleep` but no longer report it there) the live value equals every one.
func baselineRestored(want, custom map[string]int, live func() (int, error)) bool {
	matched := true
	for source, value := range want {
		matched = matched && custom[source] == value
	}
	if matched {
		return true
	}
	value, err := live()
	return err == nil && allValues(want, value)
}

func (a *platformApplier) Close(context.Context) error { return nil }

func (a *platformApplier) captureBaseline(ctx context.Context) error {
	if _, err := os.Lstat(a.baselinePath); err == nil {
		_, err = a.loadBaseline()
		return err
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	values, err := readPMSet(ctx)
	if err != nil {
		return err
	}
	body, _ := json.Marshal(pmsetBaseline{Schema: baselineSchema, Values: values})
	file, err := os.OpenFile(a.baselinePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err = file.Write(body); err == nil {
		err = file.Sync()
	}
	return errors.Join(err, file.Close())
}

func (a *platformApplier) loadBaseline() (pmsetBaseline, error) {
	info, err := os.Lstat(a.baselinePath)
	if err != nil {
		return pmsetBaseline{}, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || info.Size() > 4096 {
		return pmsetBaseline{}, ErrInvalidConfig
	}
	body, err := os.ReadFile(a.baselinePath)
	if err != nil {
		return pmsetBaseline{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var baseline pmsetBaseline
	if decoder.Decode(&baseline) != nil || decoder.Decode(&json.RawMessage{}) != io.EOF || baseline.Schema != baselineSchema || len(baseline.Values) == 0 {
		return pmsetBaseline{}, ErrInvalidConfig
	}
	// Only what readPMSet records: a known power source and disablesleep 0 or 1.
	for source, value := range baseline.Values {
		if source != "Battery Power" && source != "AC Power" && source != "UPS Power" || value != 0 && value != 1 {
			return pmsetBaseline{}, ErrInvalidConfig
		}
	}
	return baseline, nil
}

func readPMSet(ctx context.Context) (map[string]int, error) {
	command := exec.CommandContext(ctx, "/usr/bin/pmset", "-g", "custom")
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output
	if err := command.Run(); err != nil {
		return nil, err
	}
	values := make(map[string]int)
	sections := make(map[string]bool)
	section := ""
	for _, line := range strings.Split(output.String(), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasSuffix(trimmed, ":") {
			candidate := strings.TrimSuffix(trimmed, ":")
			if candidate == "Battery Power" || candidate == "AC Power" || candidate == "UPS Power" {
				section = candidate
				sections[section] = true
			} else {
				section = ""
			}
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) == 2 && fields[0] == "disablesleep" {
			value, err := strconv.Atoi(fields[1])
			if err != nil || value != 0 && value != 1 {
				return nil, ErrInvalidConfig
			}
			values[section] = value
		}
	}
	for source := range sections {
		if _, ok := values[source]; !ok {
			values[source] = 0
		}
	}
	if len(values) == 0 {
		return nil, ErrInvalidConfig
	}
	return values, nil
}
func allValues(values map[string]int, want int) bool {
	if len(values) == 0 {
		return false
	}
	for _, value := range values {
		if value != want {
			return false
		}
	}
	return true
}

// readPMSetLive reports the applied `SleepDisabled` value from the live
// `pmset -g` state. macOS 26 and later apply the `disablesleep` setting but
// hide it from `pmset -g custom`, so keep-awake verification falls back here.
func readPMSetLive(ctx context.Context) (int, error) {
	command := exec.CommandContext(ctx, "/usr/bin/pmset", "-g")
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output
	if err := command.Run(); err != nil {
		return 0, err
	}
	value, ok := parseLiveSleepDisabled(output.String())
	if !ok {
		return 0, ErrInvalidConfig
	}
	return value, nil
}

func parseLiveSleepDisabled(output string) (int, bool) {
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) == 2 && fields[0] == "SleepDisabled" {
			value, err := strconv.Atoi(fields[1])
			if err != nil || value != 0 && value != 1 {
				return 0, false
			}
			return value, true
		}
	}
	return 0, false
}
func fixedCommand(ctx context.Context, path string, args ...string) error {
	command := exec.CommandContext(ctx, path, args...)
	return command.Run()
}
