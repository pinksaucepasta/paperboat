// Package bugreport records a problem as it is reproduced, bundles the diagnostics and sends them to whoever supports
// the server.
package bugreport

import (
	"context"
	"fmt"
	"net/url"
	"time"

	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
)

// Recipient is who gets an uploaded report: the server's support address, or its own admin when it has none.
type Recipient struct {
	Server, Email string
	Known         bool // the server said whether it has a support address
}

// RecipientOf asks the server at serverURL, through its client configuration, who gets its reports.
func RecipientOf(ctx context.Context, serverURL string, configuration func(context.Context) (clientapi.ClientConfiguration, error)) Recipient {
	to := Recipient{Server: serverURL}
	if server, err := url.Parse(serverURL); err == nil && server.Host != "" {
		to.Server = server.Host
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// The report has arrived already, so a failure here only makes the next step less exact.
	if answer, err := configuration(ctx); err == nil {
		to.Email, to.Known = answer.SupportEmail, true
	}
	return to
}

// Next is what the person does with the reference.
func (r Recipient) Next() string {
	switch {
	case r.Email != "":
		return fmt.Sprintf("Write to %s, say what went wrong and include the reference.", r.Email)
	case r.Known:
		return fmt.Sprintf("Tell the admin of %s what went wrong and give them the reference. They can download the report in the admin panel.", r.Server)
	}
	return "Contact support, say what went wrong and include the reference."
}
