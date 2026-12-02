package hostruntimecmd

import (
	"context"
	"errors"
	"io"
)

// ErrTrustNotRetryable is returned because Windows adds the certificate during install without a prompt; there is nothing to re-show.
var ErrTrustNotRetryable = errors.New("Windows trusts the Paperboat certificate during install without a prompt; if browser HTTPS is not set up, a policy on this computer refused the certificate")

func RetryBrowserTrust(context.Context, io.Writer) error { return ErrTrustNotRetryable }
