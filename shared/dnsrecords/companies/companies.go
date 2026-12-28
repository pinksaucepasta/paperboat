// Package companies is what Paperboat knows about each DNS company it can use, without the modules that talk to them (dnsrecords).
package companies

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

const maxFieldSize = 16 << 10 // a service account's JSON key

var (
	ErrUnknownCompany = errors.New("Paperboat cannot use this DNS company")
	ErrSettings       = errors.New("the DNS company's settings are not complete")
)

// Field is one setting of a company's key.
type Field struct {
	Name, Label      string
	Secret, Required bool
	File             bool // a key file of the company: people name the file, the setting is its content
}

// Company is a DNS company, or a kind of name server, that Paperboat can use.
type Company struct {
	Name, Label string
	Fields      []Field
	NameServers []string // the domains of its name servers; one with a leading dot is any part of the name
	MinTTL      int      // seconds
	ExactDelete bool     // its module deletes only the record it is given, read in its code
	WholeZone   bool     // every change writes the whole zone back
	Note        string   // a lasting condition on its key, from its own documentation; one short sentence
}

// All are all companies, by name.
func All() []Company { return slices.Clone(all) }

// Lookup finds a company by its name.
func Lookup(name string) (Company, bool) {
	i := slices.IndexFunc(all, func(c Company) bool { return c.Name == name })
	if i < 0 {
		return Company{}, false
	}
	return all[i], true
}

// Find tells which company serves the zone, by its name servers. ok is false for a company Paperboat does not know by them: it
// can still be one the owner names.
func Find(nameServers []string) (company Company, ok bool) {
	for _, server := range nameServers {
		for _, c := range all {
			if slices.ContainsFunc(c.NameServers, func(known string) bool {
				if strings.HasPrefix(known, ".") {
					return strings.Contains(server, known)
				}
				return server == known || strings.HasSuffix(server, "."+known)
			}) {
				return c, true
			}
		}
	}
	return Company{}, false
}

// Check finds the company and checks its settings, returned without the empty ones. It sends nothing.
func Check(company string, settings map[string]string) (Company, map[string]string, error) {
	c, ok := Lookup(company)
	if !ok {
		return Company{}, nil, fmt.Errorf("%w: %q", ErrUnknownCompany, company)
	}
	values := map[string]string{}
	for _, f := range c.Fields {
		value := strings.TrimSpace(settings[f.Name])
		if value == "" {
			if f.Required {
				return Company{}, nil, fmt.Errorf("%w: %s needs %s (%s)", ErrSettings, c.Label, f.Name, f.Label)
			}
			continue
		}
		if len(value) > maxFieldSize || strings.ContainsRune(value, 0) {
			return Company{}, nil, fmt.Errorf("%w: %s of %s is not valid", ErrSettings, f.Name, c.Label)
		}
		values[f.Name] = value
	}
	for name := range settings {
		if !slices.ContainsFunc(c.Fields, func(f Field) bool { return f.Name == name }) {
			return Company{}, nil, fmt.Errorf("%w: %s has no setting %s", ErrSettings, c.Label, name)
		}
	}
	return c, values, nil
}
