package selfhost

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
)

// UsageKey is the name of the key the installation's edge signs its usage reports with, "" when it has none, and the public key that
// waits to replace it ("" is none).
func UsageKey(dir string) (id, next string, err error) {
	s, err := load(dir)
	if err != nil || s.Claim == nil {
		return "", "", err
	}
	for _, c := range s.Claim.Components {
		if c.Capability == "tunnel" {
			id = c.UsageKeyID
		}
	}
	if s.NextUsagePrivateKey != "" {
		next, err = usagePublicKey(s.NextUsagePrivateKey)
	}
	return id, next, err
}

func usagePublicKey(private string) (string, error) {
	b, err := encoding.DecodeString(private)
	if err != nil || len(b) != ed25519.PrivateKeySize {
		return "", errors.New("invalid usage key")
	}
	return encoding.EncodeToString(ed25519.PrivateKey(b).Public().(ed25519.PublicKey)), nil
}

// PrepareUsageKey makes the key that is to replace the current one. It is saved before anyone hears of it, so a try whose answer is
// lost is repeated with the same key.
func PrepareUsageKey(dir string) error {
	return changeState(dir, func(s *state) error {
		_, next, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return err
		}
		s.NextUsagePrivateKey = encoding.EncodeToString(next)
		return save(dir, *s)
	})
}

// UseUsageKey makes the prepared key, which the server stored as id, the one the edge signs with. The supervisor (RunWithLauncher)
// restarts the edge on it once its roles channel says so.
func UseUsageKey(dir, id, public string) error {
	return changeState(dir, func(s *state) error {
		next, err := usagePublicKey(s.NextUsagePrivateKey)
		if err != nil {
			return err
		}
		if id == "" || next != public || s.Claim == nil {
			return errors.New("the server answered for another usage key")
		}
		for i := range s.Claim.Components {
			if s.Claim.Components[i].Capability == "tunnel" {
				s.Claim.Components[i].UsageKeyID = id
			}
		}
		s.ClaimHash = claimHash(*s.Claim) // a repeated claim names the new key
		s.UsagePrivateKey, s.NextUsagePrivateKey = s.NextUsagePrivateKey, ""
		return applyClaim(context.Background(), dir, s)
	})
}

func changeState(dir string, change func(*state) error) error {
	lock, err := lockState(dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	s, err := load(dir)
	if err != nil {
		return err
	}
	return change(&s)
}
