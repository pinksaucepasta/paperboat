package main

import (
	"errors"
	"io/fs"
	"testing"

	"github.com/spf13/cobra"
)

func windowsGate(t *testing.T, root string, owner string, ownerErr error, caller string, elevated bool, args ...string) (bool, error) {
	t.Helper()
	oldRoot, oldOwner, oldCaller, oldName := windowsInstallRoot, windowsOwnerSID, windowsCaller, windowsAccountName
	t.Cleanup(func() {
		windowsInstallRoot, windowsOwnerSID, windowsCaller, windowsAccountName = oldRoot, oldOwner, oldCaller, oldName
	})
	windowsInstallRoot = func() string { return root }
	windowsOwnerSID = func() (string, error) { return owner, ownerErr }
	windowsCaller = func() (string, bool, error) { return caller, elevated, nil }
	windowsAccountName = func(string) string { return `PC\alice` }
	rootCommand := newRootCommand()
	target, _, err := rootCommand.Find(args)
	if err != nil {
		t.Fatal(err)
	}
	ran := false
	target.RunE = func(*cobra.Command, []string) error { ran = true; return nil }
	target.Run = nil
	rootCommand.SetArgs(args)
	rootCommand.SetOut(new(nopWriterWindows))
	rootCommand.SetErr(new(nopWriterWindows))
	return ran, rootCommand.Execute()
}

type nopWriterWindows struct{}

func (*nopWriterWindows) Write(p []byte) (int, error) { return len(p), nil }

const aliceSID, bobSID = "S-1-5-21-1-2-3-1001", "S-1-5-21-1-2-3-1002"

func TestWindowsOperatorGate(t *testing.T) {
	installed := t.TempDir()
	want := `Paperboat on this computer is set up for the account "PC\alice". Ask PC\alice or an administrator.`
	for _, args := range [][]string{{"status"}, {"login"}, {"setup"}, {"service", "install"}} {
		ran, err := windowsGate(t, installed, aliceSID, nil, bobSID, false, args...)
		var usage usageError
		if ran || !errors.As(err, &usage) || usage.publicMessage != want {
			t.Fatalf("%v: ran=%v err=%v", args, ran, err)
		}
	}
	oldMarker := windowsOperatorMarker
	t.Cleanup(func() { windowsOperatorMarker = oldMarker })
	windowsOperatorMarker = func() (string, error) { return `PC\alice`, nil }
	if ran, err := windowsGate(t, installed, "", fs.ErrPermission, bobSID, false, "status"); ran || publicOf(err) != want {
		t.Fatalf("unreadable record, marker: ran=%v err=%v", ran, err)
	}
	windowsOperatorMarker = func() (string, error) { return "", fs.ErrNotExist }
	if ran, err := windowsGate(t, installed, "", fs.ErrPermission, bobSID, false, "status"); ran || publicOf(err) != operatorGateMessage("") {
		t.Fatalf("unreadable record, no marker: ran=%v err=%v", ran, err)
	}
	if ran, err := windowsGate(t, installed, aliceSID, nil, aliceSID, false, "status"); !ran || err != nil {
		t.Fatalf("operator: ran=%v err=%v", ran, err)
	}
	if ran, err := windowsGate(t, installed, aliceSID, nil, bobSID, true, "status"); !ran || err != nil {
		t.Fatalf("elevated admin: ran=%v err=%v", ran, err)
	}
	if ran, err := windowsGate(t, installed, aliceSID, nil, bobSID, false, "version"); !ran || err != nil {
		t.Fatalf("exempt: ran=%v err=%v", ran, err)
	}
	if ran, err := windowsGate(t, installed+`\missing`, "", nil, bobSID, false, "status"); !ran || err != nil {
		t.Fatalf("no install: ran=%v err=%v", ran, err)
	}
}

func publicOf(err error) string {
	var usage usageError
	if errors.As(err, &usage) {
		return usage.publicMessage
	}
	return ""
}
