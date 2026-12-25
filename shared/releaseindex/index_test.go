package releaseindex

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"github.com/pinksaucepasta/paperboat/shared/releasepolicy"
)

// decodeTolerant reads an index tolerantly, as the removed Decode did.
func decodeTolerant(reader io.Reader, now time.Time) (Index, error) {
	return decode(reader, now, false)
}

func fixture() Index {
	manifest := strings.Repeat("b", 64)
	plan, err := releasepolicy.Default("2026.08.18.7", manifest, 1, "routine", "seed", []releasepolicy.PlatformTarget{{Platform: "linux", Architecture: "amd64"}})
	if err != nil {
		panic(err)
	}
	planDigest, _ := plan.PlanSHA256()
	i := Index{Schema: SchemaV1, ReleaseID: "rel_2026.08.18.7", Version: "2026.08.18.7", Channel: "stable", Severity: "routine", CreatedAt: time.Now().UTC().Add(-3 * time.Hour), Platform: "linux", Architecture: "amd64", BinaryFormat: "elf", HostdAPIMin: 1, HostdAPIMax: 2, RuntimeAPIMin: 1, RuntimeAPIMax: 2, RolloutPolicyRevision: 1, ManifestSHA256: manifest, DeploymentPlanSHA256: planDigest, DeploymentPlan: &plan}
	name := AssetName("linux", "amd64")
	i.Targets = []Target{{Component: "pb", TargetPath: name, AssetName: name, Repository: "example/paperboat-cli", DownloadURL: "https://github.com/example/paperboat-cli/releases/download/2026.08.18.7/" + name, SHA256: strings.Repeat("a", 64), Length: 100, Platform: "linux", Architecture: "amd64", BinaryFormat: "elf"}}
	return i
}

func TestDecodeAndEligibility(t *testing.T) {
	i := fixture()
	body, _ := json.Marshal(i)
	now := time.Now().UTC()
	got, err := decodeTolerant(strings.NewReader(string(body)), now)
	if err != nil || !got.EligibleFor(EligibilityInput{MachineID: "machine", Platform: "linux", Architecture: "amd64", FailureDomain: "iad-1", Now: now}) {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	if target, ok := got.Component("pb"); !ok || target.Component != "pb" {
		t.Fatal("pb target missing")
	}
}

func TestSignedDarwinTargetIsTheDirectMachOProduct(t *testing.T) {
	i := fixture()
	i.Platform, i.Architecture, i.BinaryFormat = "darwin", "arm64", "macho"
	plan, err := releasepolicy.Default(i.Version, i.ManifestSHA256, 1, "routine", "seed",
		[]releasepolicy.PlatformTarget{{Platform: "darwin", Architecture: "arm64"}})
	if err != nil {
		t.Fatal(err)
	}
	i.DeploymentPlan = &plan
	i.DeploymentPlanSHA256, _ = plan.PlanSHA256()
	target := &i.Targets[0]
	target.Platform, target.Architecture, target.BinaryFormat = "darwin", "arm64", "macho"
	target.TargetPath, target.AssetName = "pb-darwin-arm64", "pb-darwin-arm64"
	target.DownloadURL = "https://github.com/example/paperboat/releases/download/" + i.Version + "/pb-darwin-arm64"
	target.Repository = "example/paperboat"
	for _, invalid := range []bool{false, true} {
		candidate := i
		if invalid {
			candidate.BinaryFormat = "pkg"
			candidate.Targets = append([]Target(nil), i.Targets...)
			candidate.Targets[0].BinaryFormat = "pkg"
			candidate.Targets[0].AssetName += ".pkg"
			candidate.Targets[0].TargetPath += ".pkg"
			candidate.Targets[0].DownloadURL += ".pkg"
		}
		body, err := json.Marshal(candidate)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := decodeTolerant(strings.NewReader(string(body)), time.Now().UTC())
		if invalid {
			if !errors.Is(err, ErrInvalid) {
				t.Fatal("obsolete package metadata was accepted")
			}
		} else if err != nil || !decoded.AvailableForNewInstall(time.Now().UTC()) {
			t.Fatalf("direct Mach-O new install rejected: %v", err)
		}
	}
}

func TestNewInstallRejectsSignedGlobalStops(t *testing.T) {
	now := time.Now().UTC()
	base := fixture()
	if !base.AvailableForNewInstall(now) {
		t.Fatal("active release rejected for new installation")
	}
	for _, state := range []string{releasepolicy.RolloutStatePaused, releasepolicy.RolloutStateQuarantined} {
		index := fixture()
		index.DeploymentPlan.RolloutState = state
		index.DeploymentPlanSHA256, _ = index.DeploymentPlan.PlanSHA256()
		if index.AvailableForNewInstall(now) {
			t.Fatalf("%s release accepted for new installation", state)
		}
	}
	for _, edit := range []func(*Index){
		func(i *Index) { i.Revoked = true },
		func(i *Index) { i.RevokedVersions = []string{i.Version} },
		func(i *Index) { i.DeploymentPlan = nil },
		func(i *Index) { i.MinimumVersion = "2026.08.18.8" },
		func(i *Index) { i.MinimumVersion = "2026.08.18.18446744073709551616" },
	} {
		index := fixture()
		edit(&index)
		if index.AvailableForNewInstall(now) {
			t.Fatal("globally stopped release accepted for new installation")
		}
	}
}
func TestRejectsMissingAndDuplicateButReadsNewerFields(t *testing.T) {
	i := fixture()
	i.Targets = nil
	if i.Validate(time.Now()) == nil {
		t.Fatal("missing accepted")
	}
	i = fixture()
	i.Targets = append(i.Targets, i.Targets[0])
	if i.Validate(time.Now()) == nil {
		t.Fatal("duplicate target accepted")
	}
	body, _ := json.Marshal(fixture())
	body = append(body[:len(body)-1], []byte(`,"unknown":true}`)...)
	// A later publication's field is ignored, so a released updater can still update.
	if _, err := decodeTolerant(strings.NewReader(string(body)), time.Now()); err != nil {
		t.Fatalf("index with a newer field refused: %v", err)
	}
	if _, err := DecodePublished(strings.NewReader(string(body)), time.Now()); err == nil {
		t.Fatal("publisher accepted a field released updaters refuse")
	}
}
func TestManualBypassDoesNotBypassSafety(t *testing.T) {
	i := fixture()
	for index := range i.DeploymentPlan.Cohorts {
		if i.DeploymentPlan.Cohorts[index].Platform == "linux" && i.DeploymentPlan.Cohorts[index].Architecture == "amd64" {
			i.DeploymentPlan.Cohorts[index].Percentage = 100
		}
	}
	digest, err := i.DeploymentPlan.PlanSHA256()
	if err != nil {
		t.Fatal(err)
	}
	i.DeploymentPlanSHA256 = digest
	now := time.Now().UTC()
	i.CreatedAt = now
	input := EligibilityInput{MachineID: "machine", Platform: "linux", Architecture: "amd64", FailureDomain: "iad-1", Now: now, BypassCohort: true}
	if !i.EligibleFor(input) {
		t.Fatal("manual cohort bypass rejected")
	}
	i.Revoked = true
	if i.EligibleFor(input) {
		t.Fatal("revoked release accepted")
	}
}

func TestRejectsNonCanonicalGitHubRepository(t *testing.T) {
	for _, repository := range []string{"example owner/paperboat", "example/paper boat", "example//paperboat", "example/paperboat/extra", " example/paperboat"} {
		i := fixture()
		i.Targets[0].Repository = repository
		i.Targets[0].DownloadURL = "https://github.com/" + repository + "/releases/download/" + i.Version + "/" + i.Targets[0].AssetName
		if i.Validate(time.Now()) == nil {
			t.Fatalf("repository %q was accepted", repository)
		}
	}
}

func TestEligibilityRequiresExactLiveTargetAndSafetyState(t *testing.T) {
	i := fixture()
	now := time.Now().UTC()
	valid := EligibilityInput{MachineID: "machine", Platform: "linux", Architecture: "amd64", FailureDomain: "iad-1", Now: now}
	if !i.EligibleFor(valid) {
		t.Fatal("valid live target rejected")
	}
	for name, input := range map[string]EligibilityInput{
		"missing domain":  valid,
		"wildcard domain": valid,
		"wrong platform":  valid,
		"wrong arch":      valid,
		"bad machine":     valid,
	} {
		switch name {
		case "missing domain":
			input.FailureDomain = ""
		case "wildcard domain":
			input.FailureDomain = "*"
		case "wrong platform":
			input.Platform = "darwin"
			input.Architecture = "arm64"
		case "wrong arch":
			input.Architecture = "arm64"
		case "bad machine":
			input.MachineID = "machine with spaces"
		}
		if i.EligibleFor(input) {
			t.Fatalf("%s accepted", name)
		}
	}
	paused := i
	paused.DeploymentPlan = clonePlan(i.DeploymentPlan)
	paused.DeploymentPlan.RolloutState = releasepolicy.RolloutStatePaused
	paused.DeploymentPlanSHA256, _ = paused.DeploymentPlan.PlanSHA256()
	if paused.EligibleFor(valid) {
		t.Fatal("paused release accepted")
	}
	quarantined := i
	quarantined.DeploymentPlan = clonePlan(i.DeploymentPlan)
	quarantined.DeploymentPlan.RolloutState = releasepolicy.RolloutStateQuarantined
	quarantined.DeploymentPlanSHA256, _ = quarantined.DeploymentPlan.PlanSHA256()
	if quarantined.EligibleFor(valid) {
		t.Fatal("quarantined release accepted")
	}
	minimum := i
	minimum.MinimumVersion = "2026.08.19.1"
	if minimum.EligibleFor(valid) {
		t.Fatal("release below signed minimum accepted")
	}
	minimum.MinimumVersion = "2026.08.18.18446744073709551616"
	if minimum.EligibleFor(valid) {
		t.Fatal("large signed minimum wrapped and accepted older release")
	}
	revoked := i
	revoked.RevokedVersions = []string{revoked.Version}
	if revoked.EligibleFor(valid) {
		t.Fatal("revoked version accepted")
	}
}

func TestEligibilityDeferralAndManualTimingBoundaries(t *testing.T) {
	i := fixture()
	now := time.Now().UTC()
	deferral, err := i.DeploymentPlan.GrantDeferral(releasepolicy.DeferralRequest{Version: i.Version, RequestedSecs: 3600, Reason: "maintenance"}, now.Add(-10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	input := EligibilityInput{MachineID: "machine", Platform: i.Platform, Architecture: i.Architecture, FailureDomain: "iad-1", Now: now, Deferral: &deferral}
	if i.EligibleFor(input) {
		t.Fatal("active deferral did not block")
	}
	input.Deferral = nil
	if !i.EligibleFor(input) {
		t.Fatal("selection without deferral rejected")
	}

	timing := fixture()
	timing.DeploymentPlan = clonePlan(timing.DeploymentPlan)
	for index := range timing.DeploymentPlan.Cohorts {
		if timing.DeploymentPlan.Cohorts[index].Platform == "linux" && timing.DeploymentPlan.Cohorts[index].Architecture == "amd64" {
			switch timing.DeploymentPlan.Cohorts[index].Name {
			case "canary":
				timing.DeploymentPlan.Cohorts[index].Percentage = 0
			case "early", "general":
				timing.DeploymentPlan.Cohorts[index].Percentage = 100
			}
		}
	}
	timing.DeploymentPlanSHA256, err = timing.DeploymentPlan.PlanSHA256()
	if err != nil {
		t.Fatal(err)
	}
	timing.CreatedAt = now.Add(-time.Second)
	manualInput := EligibilityInput{MachineID: "machine", Platform: timing.Platform, Architecture: timing.Architecture, FailureDomain: "iad-1", Now: now, BypassCohort: true}
	if timing.EligibleFor(manualInput) == false {
		t.Fatal("manual timing bypass rejected")
	}
	manualInput.BypassCohort = false
	if timing.EligibleFor(manualInput) {
		t.Fatal("normal selection bypassed wave timing")
	}
}

func TestIndexValidationBindsPlanDigestRevisionAndSeverity(t *testing.T) {
	i := fixture()
	mutated := i
	mutated.DeploymentPlanSHA256 = strings.Repeat("c", 64)
	if mutated.Validate(time.Now()) == nil {
		t.Fatal("plan digest tamper accepted")
	}
	mutated = i
	mutated.RolloutPolicyRevision++
	if mutated.Validate(time.Now()) == nil {
		t.Fatal("policy revision mismatch accepted")
	}
	mutated = i
	mutated.Severity = "critical"
	if mutated.Validate(time.Now()) == nil {
		t.Fatal("index severity mismatch accepted")
	}
}

func clonePlan(plan *releasepolicy.Plan) *releasepolicy.Plan {
	if plan == nil {
		return nil
	}
	copy := *plan
	copy.Cohorts = append([]releasepolicy.Cohort(nil), plan.Cohorts...)
	copy.Rollback.Triggers = append([]string(nil), plan.Rollback.Triggers...)
	return &copy
}

func TestDecodeRetainsPrivateTypedCausesBoundsAndRecovery(t *testing.T) {
	now := time.Now().UTC()
	body, err := json.Marshal(fixture())
	if err != nil {
		t.Fatal(err)
	}
	closed, err := os.CreateTemp(t.TempDir(), "private-index")
	if err != nil {
		t.Fatal(err)
	}
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	spy := &privateIndexError{}
	for _, reader := range []io.Reader{closed, indexErrorReader{spy}} {
		_, err := decodeTolerant(reader, now)
		if !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid index contract lost")
		}
		if reader == closed && !errors.Is(err, os.ErrClosed) {
			t.Fatal("original native read error lost")
		}
		if _, ok := reader.(indexErrorReader); ok && !errors.Is(err, spy) {
			t.Fatal("original private error lost")
		}
		if err.Error() != ErrInvalid.Error() {
			t.Fatal("private source error exposed")
		}
	}
	for _, input := range []string{`{"schema":`, `{"targets":[{"length":"PRIVATE_INDEX_VALUE"}]}`} {
		_, err := decodeTolerant(strings.NewReader(input), now)
		var syntax *json.SyntaxError
		var fieldType *json.UnmarshalTypeError
		if !errors.Is(err, ErrInvalid) || !(errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &syntax) || errors.As(err, &fieldType)) {
			t.Fatal("JSON parser cause lost")
		}
		if strings.Contains(err.Error(), "PRIVATE_INDEX_VALUE") {
			t.Fatal("private parser input exposed")
		}
	}
	oversized := string(body) + strings.Repeat(" ", 64<<10) + `{"private":"PRIVATE_TRAILER"}`
	if _, err := decodeTolerant(strings.NewReader(oversized), now); !errors.Is(err, ErrInvalid) {
		t.Fatal("oversized hidden trailer accepted")
	}
	// The exact byte limit is accepted without weakening trailer rejection.
	exact := string(body) + strings.Repeat(" ", (64<<10)-len(body))
	if _, err := decodeTolerant(strings.NewReader(exact), now); err != nil {
		t.Fatal("exact bounded valid index rejected")
	}
	if _, err := decodeTolerant(strings.NewReader(string(body)), now); err != nil {
		t.Fatal("fresh valid index did not recover")
	}
}

type privateIndexError struct{}

func (*privateIndexError) Error() string { panic("private index cause formatted") }

type indexErrorReader struct{ cause error }

func (r indexErrorReader) Read([]byte) (int, error) { return 0, r.cause }

// windowsFixture is fixture() as a Windows release for architecture; the plan names architecture when the release
// policy supports it, else windows/amd64 (an unsupported architecture cannot have a plan).
func windowsFixture(t *testing.T, architecture string) Index {
	t.Helper()
	windows := fixture()
	windows.Platform, windows.Architecture, windows.BinaryFormat = "windows", architecture, "pe"
	planned := architecture
	if !releasepolicy.IsPlatform("windows", architecture) {
		planned = "amd64"
	}
	plan, err := releasepolicy.Default(windows.Version, windows.ManifestSHA256, 1, "routine", "seed", []releasepolicy.PlatformTarget{{Platform: "windows", Architecture: planned}})
	if err != nil {
		t.Fatal(err)
	}
	windows.DeploymentPlan = &plan
	windows.DeploymentPlanSHA256, _ = plan.PlanSHA256()
	name := AssetName("windows", architecture)
	target := &windows.Targets[0]
	target.Platform, target.Architecture, target.BinaryFormat = "windows", architecture, "pe"
	target.TargetPath, target.AssetName = name, name
	target.DownloadURL = "https://github.com/example/paperboat-cli/releases/download/" + windows.Version + "/" + name
	windows.Stability, windows.NativeTested, windows.TestedWindowsBuilds = "stable", true, []string{"26100"}
	windows.OpenSSHPackageID, windows.OpenSSHApprovedVersion = "Microsoft.OpenSSH.Preview", "10.0.0.0"
	return windows
}

// TRK28: a Windows update is selected only for amd64 and arm64. Both guards hold it, the index's own platform check
// and the release policy's supported targets, so each is checked as well as the whole signed index.
func TestTRK28WindowsArchitectureSelectionAcceptsAMD64AndARM64Only(t *testing.T) {
	for _, test := range []struct {
		architecture string
		valid        bool
	}{
		{architecture: "amd64", valid: true},
		{architecture: "arm64", valid: true},
		{architecture: "386"},
		{architecture: "arm"},
		{architecture: ""},
	} {
		if got := validPlatform("windows", test.architecture, "pe"); got != test.valid {
			t.Errorf("index platform check: architecture %q valid=%t want=%t", test.architecture, got, test.valid)
		}
		if got := releasepolicy.IsPlatform("windows", test.architecture); got != test.valid {
			t.Errorf("release policy: architecture %q valid=%t want=%t", test.architecture, got, test.valid)
		}
		if got := windowsFixture(t, test.architecture).Validate(time.Now().UTC()) == nil; got != test.valid {
			t.Errorf("signed index: architecture %q valid=%t want=%t", test.architecture, got, test.valid)
		}
	}
}

func TestAuthenticodeMarkIsOnlyValidOnAWindowsTarget(t *testing.T) {
	windows := windowsFixture(t, "amd64")
	decode := func(index Index) (Index, error) {
		body, _ := json.Marshal(index)
		return decodeTolerant(strings.NewReader(string(body)), time.Now().UTC())
	}
	for _, marked := range []bool{false, true} {
		windows.Targets[0].AuthenticodeSigned = marked
		got, err := decode(windows)
		if err != nil || got.Targets[0].AuthenticodeSigned != marked {
			t.Fatalf("marked=%v: %+v %v", marked, got.Targets, err)
		}
	}
	linux := fixture()
	linux.Targets[0].AuthenticodeSigned = true
	if _, err := decode(linux); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a Linux target marked Authenticode-signed was accepted: %v", err)
	}
}

// A machine whose clock is far behind the signer cannot see a release created
// in its future: Validate refuses anything more than five minutes ahead, and
// the eligibility and new-install gates refuse every release before CreatedAt.
func TestMachineClockBehindCreatedAtIsRefused(t *testing.T) {
	i := fixture()
	now := time.Now().UTC()
	i.CreatedAt = now.Add(5*time.Minute + time.Second)
	if err := i.Validate(now); !errors.Is(err, ErrInvalid) {
		t.Fatalf("CreatedAt 5m1s after now was accepted: %v", err)
	}
	i.CreatedAt = now.Add(5 * time.Minute)
	if err := i.Validate(now); err != nil {
		t.Fatalf("CreatedAt exactly 5m after now was rejected: %v", err)
	}

	i = fixture()
	i.CreatedAt = now.Add(time.Minute)
	if err := i.Validate(now); err != nil {
		t.Fatalf("CreatedAt 1m after now (within tolerance) was rejected by Validate: %v", err)
	}
	input := EligibilityInput{MachineID: "machine", Platform: i.Platform, Architecture: i.Architecture, FailureDomain: "iad-1", Now: now}
	if i.EligibleFor(input) {
		t.Fatal("release created after the machine clock was eligible")
	}
	if i.AvailableForNewInstall(now) {
		t.Fatal("release created after the machine clock was available for a new install")
	}
	i.CreatedAt = now
	if !i.AvailableForNewInstall(now) {
		t.Fatal("release created exactly at the machine clock was refused for a new install")
	}
}

// The signed channel binds the target path: stable is the asset name, next is next/<asset>; any other channel or
// a path of the other channel is invalid. Only route next selects the next channel.
func TestChannelBindsTheTargetPath(t *testing.T) {
	now := time.Now().UTC()
	for _, test := range []struct {
		channel, path string
		valid         bool
	}{
		{"stable", "pb-linux-amd64", true},
		{"next", "next/pb-linux-amd64", true},
		{"next", "pb-linux-amd64", false},
		{"stable", "next/pb-linux-amd64", false},
		{"beta", "beta/pb-linux-amd64", false},
		{"", "pb-linux-amd64", false},
	} {
		i := fixture()
		i.Channel, i.Targets[0].TargetPath = test.channel, test.path
		if (i.Validate(now) == nil) != test.valid {
			t.Errorf("channel %q path %q: valid = %v", test.channel, test.path, !test.valid)
		}
	}
	for route, want := range map[string]string{"": "stable", "canary": "stable", "Next": "stable", "next": "next"} {
		t.Setenv(httptransport.RouteEnv, route)
		if got := Channel(); got != want {
			t.Errorf("route %q: channel %q, want %q", route, got, want)
		}
	}
	// The machine's saved route (pb config set route) decides it too; the environment overrides it.
	t.Cleanup(func() { httptransport.SetRouteSource(nil) })
	httptransport.SetRouteSource(func() string { return "next" })
	t.Setenv(httptransport.RouteEnv, "")
	if got := Channel(); got != ChannelNext {
		t.Errorf("saved route next: channel %q, want next", got)
	}
	t.Setenv(httptransport.RouteEnv, "canary")
	if got := Channel(); got != ChannelStable {
		t.Errorf("saved route next, %s=canary: channel %q, want stable", httptransport.RouteEnv, got)
	}
	if !Newer("2026.12.02.10", "2026.12.02.9") || Newer("2026.12.02.1", "2026.12.02.1") {
		t.Error("Newer compares release versions numerically")
	}
}

func TestParseImagesRefusesAnythingNotPinnedToItsContent(t *testing.T) {
	digest := "@sha256:" + strings.Repeat("a", 64)
	list := func(version, image string) []byte {
		body, _ := json.Marshal(Images{Version: version, Images: map[string]string{"edge": "example.test/edge:1" + digest, "server": image}})
		return body
	}
	got, err := ParseImages(list("2026.12.24.1", "example.test:5000/server:2026.12.24.1"+digest), "2026.12.24.1")
	if err != nil || got.Images["edge"] != "example.test/edge:1"+digest {
		t.Fatalf("a pinned list: %+v %v", got, err)
	}
	for name, body := range map[string][]byte{
		"tag only":        list("2026.12.24.1", "example.test/server:2026.12.24.1"),
		"short digest":    list("2026.12.24.1", "example.test/server@sha256:abc"),
		"two digests":     list("2026.12.24.1", "example.test/server"+digest+digest),
		"flag":            list("2026.12.24.1", "--privileged"+digest),
		"other release":   list("2026.12.23.1", "example.test/server"+digest),
		"no images":       []byte(`{"version":"2026.12.24.1","images":{}}`),
		"not JSON":        []byte("x"),
		"larger than 64K": append(list("2026.12.24.1", "example.test/server"+digest), []byte(strings.Repeat(" ", 64<<10))...),
	} {
		if _, err := ParseImages(body, "2026.12.24.1"); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
