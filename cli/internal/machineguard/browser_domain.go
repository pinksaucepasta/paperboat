//go:build linux || darwin || windows

package machineguard

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
)

const browserDomainSchema = "paperboat.browser-domains/v1"

// browserDomains is the root-owned record of the local access domains. Default
// is the deployment's domain, recorded when the guard is installed (there is no
// built-in one); Private is what the guard proved of each OS user's own domains.
type browserDomains struct {
	Schema  string                              `json:"schema"`
	Default string                              `json:"default,omitempty"`
	Private map[string]map[string]*privateProof `json:"private,omitempty"`
}

// ErrBrowserDomainUnset means the guard was installed without a local access
// domain, so browser access and machine names cannot be served yet.
var ErrBrowserDomainUnset = errors.New("local access domain is not set up; run pb install again")

// validateBrowserDomainsFile is the protected-state check of the domain record;
// unprivileged tests replace it because they cannot create root-owned files.
var validateBrowserDomainsFile = validateOwnedRootStateFile

func loadBrowserDomains(state string) (browserDomains, error) {
	result := browserDomains{Schema: browserDomainSchema}
	if state == "" {
		return result, nil
	} // In-memory guard test instances have no persistent state.
	data, err := readGuardState(filepath.Join(state, "browser-domains.json"), "browser-domains.json", validateBrowserDomainsFile)
	if errors.Is(err, os.ErrNotExist) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	return decodeBrowserDomains(data)
}
func decodeBrowserDomains(data []byte) (browserDomains, error) {
	result := browserDomains{}
	decoder := json.NewDecoder(bytes.NewReader(data))
	// A file this or another release wrote: fields it does not know are ignored, so an update or a rollback still loads it.
	if err := decoder.Decode(&result); err != nil {
		return result, errors.New("invalid protected browser domain selection; reinstall Paperboat")
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return result, errors.New("invalid trailing protected browser domain selection")
	}
	if result.Schema != browserDomainSchema || len(result.Private) > 512 {
		return result, errors.New("invalid protected browser domain selection; preserved")
	}
	if result.Default != "" {
		if normalized, e := splitdns.NormalizeBrowserDomain(result.Default); e != nil || normalized != result.Default {
			return result, errors.New("invalid protected browser domain selection; preserved")
		}
	}
	for owner, held := range result.Private {
		for domain, proof := range held {
			if normalized, e := splitdns.NormalizeBrowserDomain(domain); !validBrowserDomainOwner(owner) || e != nil || normalized != domain || proof == nil {
				return result, errors.New("invalid protected browser domain selection; preserved")
			}
		}
	}
	return result, nil
}

// localBrowserDomain is the domain every computer's names live under.
func localBrowserDomain(state string) (string, error) {
	domains, err := loadBrowserDomains(state)
	if err == nil && domains.Default == "" {
		err = ErrBrowserDomainUnset
	}
	return domains.Default, err
}

// recordDefaultBrowserDomain stores the deployment's local access domain. An
// empty domain keeps the recorded one. Callers hold the guard lifecycle lock.
func recordDefaultBrowserDomain(state, domain string) error {
	if domain == "" {
		return nil
	}
	domain, err := splitdns.NormalizeBrowserDomain(domain)
	if err != nil {
		return err
	}
	domains, err := loadBrowserDomains(state)
	if err != nil {
		return err
	}
	if domains.Default == domain {
		return nil
	}
	domains.Default = domain
	return writeBrowserDomains(state, domains)
}

func writeBrowserDomains(state string, domains browserDomains) error {
	data, err := json.Marshal(domains)
	if err != nil {
		return err
	}
	if len(data) > maxGuardState {
		return errors.New("protected browser domain selection capacity reached")
	}
	return writeGuardState(filepath.Join(state, "browser-domains.json"), data)
}

// Full guard uninstall retires all system trust first, then removes the protected selection.
func removeBrowserDomainSelection(state string) error {
	if _, err := loadBrowserDomains(state); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(state, "browser-domains.json")); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
