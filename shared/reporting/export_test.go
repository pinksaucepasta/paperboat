package reporting

import "github.com/getsentry/sentry-go"

// NewTestReporter is a reporter with the production export filters that sends to transport.
func NewTestReporter(component string, transport sentry.Transport) (*Reporter, error) {
	client, err := sentry.NewClient(options(component, "release", "https://public@example.invalid/1", transport))
	if err != nil {
		return nil, err
	}
	return &Reporter{client: client, hub: sentry.NewHub(client, sentry.NewScope()), enabled: true, component: component, flood: NewFloodGuard(""), localFault: func(Fault) {}}, nil
}
