//go:build !darwin && !linux

package hostruntimecmd

// AdministratorRequiredError is the macOS and Linux sudo refusal; elsewhere nothing returns it.
type AdministratorRequiredError struct {
	Step   string
	Reason string
}

func (e *AdministratorRequiredError) Error() string {
	return e.Step + " needs administrator rights, and " + e.Reason
}
