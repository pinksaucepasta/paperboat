package reporting

// InternalFailure is a failure of the component itself (its configuration, its own state), never of the request it
// was answering. Stage names the check that found it; the component reports it once per streak of that stage
// (FailStreak) and answers its visitor 5xx with a reference, never "not found".
type InternalFailure struct {
	Stage string
	Err   error
}

func (f InternalFailure) Error() string { return f.Stage + ": " + f.Err.Error() }

func (f InternalFailure) Unwrap() error { return f.Err }
