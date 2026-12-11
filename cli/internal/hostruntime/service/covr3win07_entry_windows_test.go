//go:build windows

package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestCovR3Win07RunWindowsSystemServiceRefusesInvalidEntry(t *testing.T) {
	called := false
	run := func(context.Context) error {
		called = true
		return nil
	}
	for _, tc := range []struct {
		name    string
		svcName string
		run     func(context.Context) error
	}{
		{name: "empty name", svcName: "", run: run},
		{name: "257 char name", svcName: strings.Repeat("a", 257), run: run},
		{name: "nil run", svcName: "PaperboatCovR3Win07", run: nil},
	} {
		err := RunWindowsSystemService(tc.svcName, tc.run)
		if !errors.Is(err, ErrWindowsServiceEntry) {
			t.Errorf("%s: err=%v, want ErrWindowsServiceEntry", tc.name, err)
		}
	}
	if called {
		t.Fatal("run was invoked for an invalid service entry")
	}
}

func TestCovR3Win07RunWindowsSystemServiceWithReadyRefusesInvalidEntry(t *testing.T) {
	called := false
	run := func(context.Context, func() error) error {
		called = true
		return nil
	}
	for _, tc := range []struct {
		name    string
		svcName string
		run     func(context.Context, func() error) error
	}{
		{name: "empty name", svcName: "", run: run},
		{name: "257 char name", svcName: strings.Repeat("a", 257), run: run},
		{name: "nil run", svcName: "PaperboatCovR3Win07", run: nil},
	} {
		err := RunWindowsSystemServiceWithReady(tc.svcName, tc.run)
		if !errors.Is(err, ErrWindowsServiceEntry) {
			t.Errorf("%s: err=%v, want ErrWindowsServiceEntry", tc.name, err)
		}
	}
	if called {
		t.Fatal("run was invoked for an invalid service entry")
	}
}

func TestCovR3Win07ValidateServiceEntry(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "pb.exe")
	if err := os.WriteFile(exe, []byte("covr3win07"), 0o600); err != nil {
		t.Fatal(err)
	}
	txtExe := filepath.Join(dir, "pb.txt")
	if err := os.WriteFile(txtExe, []byte("covr3win07"), 0o600); err != nil {
		t.Fatal(err)
	}
	dirExe := filepath.Join(dir, "fake.exe")
	if err := os.Mkdir(dirExe, 0o755); err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || user == nil || user.User.Sid == nil {
		t.Fatalf("resolve current token SID: %v", err)
	}
	sid := user.User.Sid.String()
	repeatArgs := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = "ok"
		}
		return out
	}
	valid := func() ServiceEntryConfig {
		return ServiceEntryConfig{
			Name:        "PaperboatCovR3Win07",
			Executable:  exe,
			Arguments:   []string{"ok"},
			EnrolledSID: sid,
			Environment: map[string]string{"GOOD": "1"},
		}
	}
	if err := validateServiceEntry(valid()); err != nil {
		t.Fatalf("valid baseline rejected: %v", err)
	}
	for _, tc := range []struct {
		name    string
		mutate  func(*ServiceEntryConfig)
		wantErr bool
	}{
		{name: "256 char name accepted", mutate: func(c *ServiceEntryConfig) { c.Name = strings.Repeat("a", 256) }},
		{name: "uppercase EXE extension accepted", mutate: func(c *ServiceEntryConfig) { c.Executable = filepath.Join(dir, "PB.EXE") }},
		{name: "32 arguments accepted", mutate: func(c *ServiceEntryConfig) { c.Arguments = repeatArgs(32) }},
		{name: "empty name", mutate: func(c *ServiceEntryConfig) { c.Name = "" }, wantErr: true},
		{name: "257 char name", mutate: func(c *ServiceEntryConfig) { c.Name = strings.Repeat("a", 257) }, wantErr: true},
		{name: "relative executable", mutate: func(c *ServiceEntryConfig) { c.Executable = "pb.exe" }, wantErr: true},
		{name: "non-exe executable", mutate: func(c *ServiceEntryConfig) { c.Executable = txtExe }, wantErr: true},
		{name: "missing executable", mutate: func(c *ServiceEntryConfig) { c.Executable = filepath.Join(dir, "missing.exe") }, wantErr: true},
		{name: "directory executable", mutate: func(c *ServiceEntryConfig) { c.Executable = dirExe }, wantErr: true},
		{name: "non-canonical SID", mutate: func(c *ServiceEntryConfig) { c.EnrolledSID = strings.ToLower(sid) }, wantErr: true},
		{name: "garbage SID", mutate: func(c *ServiceEntryConfig) { c.EnrolledSID = "not-a-sid" }, wantErr: true},
		{name: "33 arguments", mutate: func(c *ServiceEntryConfig) { c.Arguments = repeatArgs(33) }, wantErr: true},
		{name: "empty argument", mutate: func(c *ServiceEntryConfig) { c.Arguments = []string{""} }, wantErr: true},
		{name: "NUL argument", mutate: func(c *ServiceEntryConfig) { c.Arguments = []string{"a\x00b"} }, wantErr: true},
		{name: "LF argument", mutate: func(c *ServiceEntryConfig) { c.Arguments = []string{"a\nb"} }, wantErr: true},
		{name: "CRLF argument", mutate: func(c *ServiceEntryConfig) { c.Arguments = []string{"a\r\nb"} }, wantErr: true},
		{name: "overlong argument", mutate: func(c *ServiceEntryConfig) { c.Arguments = []string{strings.Repeat("x", 4097)} }, wantErr: true},
		{name: "hyphen env key", mutate: func(c *ServiceEntryConfig) { c.Environment = map[string]string{"BAD-KEY": "1"} }, wantErr: true},
		{name: "empty env key", mutate: func(c *ServiceEntryConfig) { c.Environment = map[string]string{"": "1"} }, wantErr: true},
		{name: "space env key", mutate: func(c *ServiceEntryConfig) { c.Environment = map[string]string{"BAD KEY": "1"} }, wantErr: true},
		{name: "LF env value", mutate: func(c *ServiceEntryConfig) { c.Environment = map[string]string{"GOOD": "a\nb"} }, wantErr: true},
		{name: "NUL env value", mutate: func(c *ServiceEntryConfig) { c.Environment = map[string]string{"GOOD": "a\x00b"} }, wantErr: true},
	} {
		cfg := valid()
		tc.mutate(&cfg)
		err := validateServiceEntry(cfg)
		if tc.wantErr {
			if !errors.Is(err, ErrWindowsServiceEntry) {
				t.Errorf("%s: err=%v, want ErrWindowsServiceEntry", tc.name, err)
			}
		} else if err != nil {
			t.Errorf("%s: err=%v, want nil", tc.name, err)
		}
	}
}
