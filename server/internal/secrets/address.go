package secrets

import (
	"errors"
	"net/url"
	"strings"
)

// ErrAddressChanged refuses a changed address: a stored secret is only used at the address it was entered for. Whoever may change the address
// cannot read the secret, so sending it to a new address would hand it to them.
var ErrAddressChanged = errors.New("the address changed, so its password or secret must be entered again")

// SameHost reports whether two URLs name the same host and port.
func SameHost(a, b string) bool {
	first, err := url.Parse(a)
	second, otherErr := url.Parse(b)
	return err == nil && otherErr == nil && strings.EqualFold(first.Host, second.Host)
}
