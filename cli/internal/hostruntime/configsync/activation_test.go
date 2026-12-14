package configsync

import (
	"context"
	"errors"
	"testing"
	"time"
)

type fakeCredentialSource struct {
	credential  Credential
	err         error
	invalidated int
}

func (s *fakeCredentialSource) Credential(context.Context) (Credential, error) {
	return s.credential, s.err
}
func (s *fakeCredentialSource) InvalidateCredential() { s.invalidated++ }

type fakeRuntime struct {
	starts, shutdowns int
	startErr          error
}

func (r *fakeRuntime) Start(context.Context) error {
	r.starts++
	return r.startErr
}
func (r *fakeRuntime) Shutdown(context.Context) error {
	r.shutdowns++
	return nil
}

func TestAuthorizedRuntimeStartDoesNotStartRuntimeWithoutEligibility(t *testing.T) {
	source := &fakeCredentialSource{err: ErrAuthorization}
	runtime := &fakeRuntime{}
	authorized := &AuthorizedRuntime{credentials: source, runtime: runtime}
	if err := authorized.Start(context.Background()); !errors.Is(err, ErrAuthorization) || runtime.starts != 0 {
		t.Fatalf("start error = %v, runtime starts = %d", err, runtime.starts)
	}
}

func TestAuthorizedRuntimeStartRequiresCompleteBinding(t *testing.T) {
	source := &fakeCredentialSource{credential: Credential{Value: "token", EnvironmentID: "env", MachineID: "helper", AssignmentID: "assignment", ExpiresAt: time.Now().Add(time.Minute)}}
	runtime := &fakeRuntime{}
	authorized := &AuthorizedRuntime{credentials: source, runtime: runtime}
	if err := authorized.Start(context.Background()); !errors.Is(err, ErrAuthorization) || runtime.starts != 0 || source.invalidated != 1 {
		t.Fatalf("start error = %v, runtime starts = %d, invalidated = %d", err, runtime.starts, source.invalidated)
	}
}

func TestAuthorizedRuntimeRevalidatesAndClearsAuthorizationOnShutdown(t *testing.T) {
	source := &fakeCredentialSource{credential: Credential{
		Value: "token", EnvironmentID: "env", MachineID: "helper", AssignmentID: "assignment",
		WarningRevision: "warning-1", ExpiresAt: time.Now().Add(time.Minute),
	}}
	engine := &fakeRuntime{}
	authorized := &AuthorizedRuntime{credentials: source, runtime: engine}
	if err := authorized.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := authorized.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if engine.starts != 1 {
		t.Fatalf("starts = %d", engine.starts)
	}
	if err := authorized.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if source.invalidated != 1 || engine.shutdowns != 1 {
		t.Fatalf("invalidated = %d, shutdowns = %d", source.invalidated, engine.shutdowns)
	}
}
