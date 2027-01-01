package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
)

func TestServiceStatus(t *testing.T) {
	original := adminCall
	t.Cleanup(func() { adminCall = original })

	testSentinel := errors.New("cov admin call failure")
	testWant := adminapi.Status{
		Version:     "2026.12.9-cov",
		LoginUser:   "cov-login-user",
		Online:      true,
		HostRunning: true,
		HostReady:   true,
		Sessions:    true,
		Root:        true,
		RecipeBound: true,
		Update:      "cov-update-outcome",
	}
	testResult, err := json.Marshal(testWant)
	if err != nil {
		t.Fatal(err)
	}

	var seenOp adminapi.Op
	installFake := func(response adminapi.Response, callErr error) {
		adminCall = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
			seenOp = request.Op
			return response, callErr
		}
	}

	// OK with a decodable Result: every Status field comes back, and the call asked for OpStatus.
	installFake(adminapi.Response{OK: true, Result: testResult}, nil)
	got, err := serviceStatus(context.Background())
	if err != nil {
		t.Fatalf("serviceStatus OK: %v", err)
	}
	if got != testWant {
		t.Errorf("serviceStatus = %+v, want %+v", got, testWant)
	}
	if seenOp != adminapi.OpStatus {
		t.Errorf("serviceStatus asked for op %q, want %q", seenOp, adminapi.OpStatus)
	}

	// Call error: passed through unchanged, zero Status.
	installFake(adminapi.Response{OK: true, Result: testResult}, testSentinel)
	got, err = serviceStatus(context.Background())
	if !errors.Is(err, testSentinel) {
		t.Errorf("serviceStatus call-error = %v, want sentinel %v", err, testSentinel)
	}
	if got != (adminapi.Status{}) {
		t.Errorf("serviceStatus call-error status = %+v, want zero", got)
	}

	// !OK: the response's error sentence is the error, not a decode of Result and not nil.
	installFake(adminapi.Response{OK: false, Error: "cov service refused"}, nil)
	got, err = serviceStatus(context.Background())
	if err == nil || err.Error() != "cov service refused" {
		t.Errorf("serviceStatus !OK = %v, want %q", err, "cov service refused")
	}
	if got != (adminapi.Status{}) {
		t.Errorf("serviceStatus !OK status = %+v, want zero", got)
	}

	// OK with malformed Result: a decode error, not a zero Status with nil error.
	installFake(adminapi.Response{OK: true, Result: json.RawMessage("not-json")}, nil)
	got, err = serviceStatus(context.Background())
	if err == nil {
		t.Errorf("serviceStatus malformed Result = %+v with nil error, want a decode error", got)
	}
}

func TestSameBuildActiveWiring(t *testing.T) {
	originalCall := adminCall
	originalVerify := verifyInstalledBinary
	originalSSH := managedSSHRunningCheck
	t.Cleanup(func() {
		adminCall = originalCall
		verifyInstalledBinary = originalVerify
		managedSSHRunningCheck = originalSSH
	})

	testSource := installsource.Source{Version: "2026.12.9-cov", SHA256: "cov-nonempty-sha"}
	responseFor := func(status adminapi.Status) adminapi.Response {
		result, err := json.Marshal(status)
		if err != nil {
			t.Fatal(err)
		}
		return adminapi.Response{OK: true, Result: result}
	}

	var testResponse adminapi.Response
	var testCallErr error
	var seenOp adminapi.Op
	adminCall = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		seenOp = request.Op
		return testResponse, testCallErr
	}

	verifyOK := true
	var verifiedSource installsource.Source
	verifyInstalledBinary = func(source installsource.Source) bool {
		verifiedSource = source
		return verifyOK
	}

	sshok := true
	managedSSHRunningCheck = func(context.Context) bool { return sshok }

	testMatching := adminapi.Status{Version: testSource.Version, Online: true, HostReady: true}
	callErrSentinel := errors.New("cov same-build admin failure")

	testReset := func() {
		testResponse = responseFor(testMatching)
		testCallErr = nil
		verifyOK = true
		sshok = true
		verifiedSource = installsource.Source{}
		seenOp = ""
	}

	// All three edges agree: current. The verify edge must receive this exact source.
	testReset()
	if !sameBuildActive(context.Background(), testSource) {
		t.Fatal("sameBuildActive with matching status, verified bytes and managed SSH = false, want true")
	}
	if verifiedSource != testSource {
		t.Errorf("verify seam got source %+v, want %+v", verifiedSource, testSource)
	}
	if seenOp != adminapi.OpStatus {
		t.Errorf("sameBuildActive status call op = %q, want %q", seenOp, adminapi.OpStatus)
	}

	cases := []struct {
		name  string
		setup func()
	}{
		{"installed bytes do not verify", func() { verifyOK = false }},
		{"managed SSH down", func() { sshok = false }},
		{"other version running", func() {
			testResponse = responseFor(adminapi.Status{Version: "1-cov-other", Online: true, HostReady: true})
		}},
		{"status call fails", func() { testCallErr = callErrSentinel }},
		{"status refused", func() {
			testResponse = adminapi.Response{OK: false, Error: "cov refused"}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			testReset()
			tc.setup()
			if sameBuildActive(context.Background(), testSource) {
				t.Errorf("%s counted as current", tc.name)
			}
		})
	}
}
