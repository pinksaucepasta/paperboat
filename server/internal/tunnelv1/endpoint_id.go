package tunnelv1

import (
	"errors"
	"regexp"
)

var endpointIDPattern = regexp.MustCompile(`^endpoint_[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// validateEndpointID accepts the canonical endpoint identity, independent of its hostname.
func validateEndpointID(value string) error {
	if !endpointIDPattern.MatchString(value) {
		return errors.New("must be endpoint_ followed by a canonical lowercase UUIDv4")
	}
	return nil
}
