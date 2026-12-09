package updated

import "errors"

// errInvalidWindowsActivation was in windows_transaction.go (deleted with the Windows activator, P6).
// TODO(l9-p7): runtime_status_wait.go goes with the rest of the old activation path.
var errInvalidWindowsActivation = errors.New("invalid Windows activation transaction")
