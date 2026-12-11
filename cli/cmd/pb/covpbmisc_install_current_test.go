package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
)

func TestCovPbMiscServiceStatus(t *testing.T) {
	original := adminCall
	t.Cleanup(func() { adminCall = original })

	covPbMiscSentinel := errors.New("cov admin call failure")
	covPbMiscWant := adminapi.Status{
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
	covPbMiscResult, err := json.Marshal(covPbMiscWant)
	if err != nil {
		t.Fatal(err)
	}

	var covPbMiscSeenOp adminapi.Op
	covPbMiscInstallFake := func(response adminapi.Response, callErr error) {
		adminCall = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
			covPbMiscSeenOp = request.Op
			return response, callErr
		}
	}

	// OK with a decodable Result: every Status field comes back, and the call asked for OpStatus.
	covPbMiscInstallFake(adminapi.Response{OK: true, Result: covPbMiscResult}, nil)
	got, err := serviceStatus(context.Background())
	if err != nil {
		t.Fatalf("serviceStatus OK: %v", err)
	}
	if got != covPbMiscWant {
		t.Errorf("serviceStatus = %+v, want %+v", got, covPbMiscWant)
	}
	if covPbMiscSeenOp != adminapi.OpStatus {
		t.Errorf("serviceStatus asked for op %q, want %q", covPbMiscSeenOp, adminapi.OpStatus)
	}

	// Call error: passed through unchanged, zero Status.
	covPbMiscInstallFake(adminapi.Response{OK: true, Result: covPbMiscResult}, covPbMiscSentinel)
	got, err = serviceStatus(context.Background())
	if !errors.Is(err, covPbMiscSentinel) {
		t.Errorf("serviceStatus call-error = %v, want sentinel %v", err, covPbMiscSentinel)
	}
	if got != (adminapi.Status{}) {
		t.Errorf("serviceStatus call-error status = %+v, want zero", got)
	}

	// !OK: the response's error sentence is the error, not a decode of Result and not nil.
	covPbMiscInstallFake(adminapi.Response{OK: false, Error: "cov service refused"}, nil)
	got, err = serviceStatus(context.Background())
	if err == nil || err.Error() != "cov service refused" {
		t.Errorf("serviceStatus !OK = %v, want %q", err, "cov service refused")
	}
	if got != (adminapi.Status{}) {
		t.Errorf("serviceStatus !OK status = %+v, want zero", got)
	}

	// OK with malformed Result: a decode error, not a zero Status with nil error.
	covPbMiscInstallFake(adminapi.Response{OK: true, Result: json.RawMessage("not-json")}, nil)
	got, err = serviceStatus(context.Background())
	if err == nil {
		t.Errorf("serviceStatus malformed Result = %+v with nil error, want a decode error", got)
	}
}

func TestCovPbMiscSameBuildActiveWiring(t *testing.T) {
	covPbMiscOriginalCall := adminCall
	covPbMiscOriginalVerify := verifyInstalledBinary
	covPbMiscOriginalSSH := managedSSHRunningCheck
	t.Cleanup(func() {
		adminCall = covPbMiscOriginalCall
		verifyInstalledBinary = covPbMiscOriginalVerify
		managedSSHRunningCheck = covPbMiscOriginalSSH
	})

	covPbMiscSource := installsource.Source{Version: "2026.12.9-cov", SHA256: "cov-nonempty-sha"}
	covPbMiscResponseFor := func(status adminapi.Status) adminapi.Response {
		result, err := json.Marshal(status)
		if err != nil {
			t.Fatal(err)
		}
		return adminapi.Response{OK: true, Result: result}
	}

	var covPbMiscResponse adminapi.Response
	var covPbMiscCallErr error
	var covPbMiscSeenOp adminapi.Op
	adminCall = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		covPbMiscSeenOp = request.Op
		return covPbMiscResponse, covPbMiscCallErr
	}

	covPbMiscVerifyOK := true
	var covPbMiscVerifiedSource installsource.Source
	verifyInstalledBinary = func(source installsource.Source) bool {
		covPbMiscVerifiedSource = source
		return covPbMiscVerifyOK
	}

	covPbMiscSSHOK := true
	managedSSHRunningCheck = func(context.Context) bool { return covPbMiscSSHOK }

	covPbMiscMatching := adminapi.Status{Version: covPbMiscSource.Version, Online: true, HostReady: true}
	covPbMiscCallErrSentinel := errors.New("cov same-build admin failure")

	covPbMiscReset := func() {
		covPbMiscResponse = covPbMiscResponseFor(covPbMiscMatching)
		covPbMiscCallErr = nil
		covPbMiscVerifyOK = true
		covPbMiscSSHOK = true
		covPbMiscVerifiedSource = installsource.Source{}
		covPbMiscSeenOp = ""
	}

	// All three edges agree: current. The verify edge must receive this exact source.
	covPbMiscReset()
	if !sameBuildActive(context.Background(), covPbMiscSource) {
		t.Fatal("sameBuildActive with matching status, verified bytes and managed SSH = false, want true")
	}
	if covPbMiscVerifiedSource != covPbMiscSource {
		t.Errorf("verify seam got source %+v, want %+v", covPbMiscVerifiedSource, covPbMiscSource)
	}
	if covPbMiscSeenOp != adminapi.OpStatus {
		t.Errorf("sameBuildActive status call op = %q, want %q", covPbMiscSeenOp, adminapi.OpStatus)
	}

	cases := []struct {
		name  string
		setup func()
	}{
		{"installed bytes do not verify", func() { covPbMiscVerifyOK = false }},
		{"managed SSH down", func() { covPbMiscSSHOK = false }},
		{"other version running", func() {
			covPbMiscResponse = covPbMiscResponseFor(adminapi.Status{Version: "1-cov-other", Online: true, HostReady: true})
		}},
		{"status call fails", func() { covPbMiscCallErr = covPbMiscCallErrSentinel }},
		{"status refused", func() {
			covPbMiscResponse = adminapi.Response{OK: false, Error: "cov refused"}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			covPbMiscReset()
			tc.setup()
			if sameBuildActive(context.Background(), covPbMiscSource) {
				t.Errorf("%s counted as current", tc.name)
			}
		})
	}
}
