package hostruntimecmd

import (
	"fmt"
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
)

// checkpointBootstrapMaterial journals its own copy of the material before runtime enrollment consumes the
// credentials in the working one, so later progress saves stay valid.
func checkpointBootstrapMaterial(stateRoot string, material bootstrap.Material, resume *bootstrap.ResumeRecord) error {
	if resume.Material == nil {
		return bootstrap.ErrResumeBinding
	}
	resume.Material = &material
	if err := bootstrap.SaveResume(stateRoot, *resume); err != nil {
		return fmt.Errorf("persist enrollment material: %w", err)
	}
	return nil
}

func rejectFreshBootstrapOverEnrollment(store *identity.Store, resumeErr error) error {
	if store == nil || !runtimeCausesOnly(resumeErr, bootstrap.ErrResumeNotFound) {
		return nil
	}
	registration, err := store.Registration()
	if runtimeCausesOnly(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect existing machine enrollment: %w", err)
	}
	if registration.MachineID != "" {
		return errAlreadyEnrolled
	}
	return nil
}
