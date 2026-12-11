//go:build darwin

package machineguard

import (
	"errors"
	"fmt"
	"sync"
	"testing"
)

// TestCovR3Mac03DarwinForEachAddressKeepsFailures pins the retire batch
// bookkeeping through the injected end func: every address (more than the
// concurrency cap of 16) is ended exactly once, successes are forgotten from
// the journal map, failures stay journalled, and the returned error joins
// every failure.
//
// Mutation: deleting only on error at protection_darwin.go:211-215 (inverted
// condition) keeps successes and drops failures; returning nil instead of
// errors.Join(results...) at :216 drops the joined failures.
func TestCovR3Mac03DarwinForEachAddressKeepsFailures(t *testing.T) {
	covR3mac03FailA := "127.100.0.3"
	covR3mac03FailB := "127.100.0.17"
	covR3mac03ErrA := errors.New("covr3mac03 sentinel failure A")
	covR3mac03ErrB := errors.New("covr3mac03 sentinel failure B")

	covR3mac03Addresses := make([]string, 0, 20)
	covR3mac03Aliases := map[string]bool{}
	for covR3mac03I := 1; covR3mac03I <= 20; covR3mac03I++ {
		covR3mac03Address := fmt.Sprintf("127.100.0.%d", covR3mac03I)
		covR3mac03Addresses = append(covR3mac03Addresses, covR3mac03Address)
		covR3mac03Aliases[covR3mac03Address] = true
	}
	covR3mac03ResetDarwinPlatform(t, t.TempDir(), covR3mac03Aliases, nil)

	var covR3mac03Mu sync.Mutex
	covR3mac03Calls := map[string]int{}
	covR3mac03End := func(covR3mac03Address string) error {
		covR3mac03Mu.Lock()
		covR3mac03Calls[covR3mac03Address]++
		covR3mac03Mu.Unlock()
		switch covR3mac03Address {
		case covR3mac03FailA:
			return covR3mac03ErrA
		case covR3mac03FailB:
			return covR3mac03ErrB
		}
		return nil
	}

	darwinPlatform.Lock()
	covR3mac03Err := darwinForEachAddress(covR3mac03Addresses, covR3mac03End)
	darwinPlatform.Unlock()
	if !errors.Is(covR3mac03Err, covR3mac03ErrA) || !errors.Is(covR3mac03Err, covR3mac03ErrB) {
		t.Fatalf("joined error = %v, want both sentinel failures", covR3mac03Err)
	}
	covR3mac03Mu.Lock()
	defer covR3mac03Mu.Unlock()
	for _, covR3mac03Address := range covR3mac03Addresses {
		if covR3mac03Calls[covR3mac03Address] != 1 {
			t.Fatalf("address %s ended %d times, want exactly once (all %d addresses)", covR3mac03Address, covR3mac03Calls[covR3mac03Address], len(covR3mac03Addresses))
		}
	}
	for _, covR3mac03Address := range covR3mac03Addresses {
		_, covR3mac03Journalled := darwinPlatform.aliases[covR3mac03Address]
		switch covR3mac03Address {
		case covR3mac03FailA, covR3mac03FailB:
			if !covR3mac03Journalled {
				t.Fatalf("failed address %s was forgotten from the journal", covR3mac03Address)
			}
		default:
			if covR3mac03Journalled {
				t.Fatalf("successfully ended address %s stayed in the journal", covR3mac03Address)
			}
		}
	}
}

// TestCovR3Mac03DarwinInactiveAddresses pins the set difference between the
// journalled aliases and the active policy: active addresses are held back,
// a nil active policy releases everything, and an empty journal is empty.
//
// Mutation: dropping the negation at protection_darwin.go:239
// (!darwinPlatform.active[address]) returns the active set instead of the
// inactive one.
func TestCovR3Mac03DarwinInactiveAddresses(t *testing.T) {
	covR3mac03A, covR3mac03B, covR3mac03C := "127.100.0.4", "127.100.0.5", "127.100.0.6"
	covR3mac03Cases := []struct {
		covR3mac03Name    string
		covR3mac03Aliases map[string]bool
		covR3mac03Active  map[string]bool
		covR3mac03Want    []string
	}{
		{
			covR3mac03Name:    "active address held back",
			covR3mac03Aliases: map[string]bool{covR3mac03A: true, covR3mac03B: true, covR3mac03C: true},
			covR3mac03Active:  map[string]bool{covR3mac03B: true},
			covR3mac03Want:    []string{covR3mac03A, covR3mac03C},
		},
		{
			covR3mac03Name:    "nil active policy releases all",
			covR3mac03Aliases: map[string]bool{covR3mac03A: true, covR3mac03B: true, covR3mac03C: true},
			covR3mac03Active:  nil,
			covR3mac03Want:    []string{covR3mac03A, covR3mac03B, covR3mac03C},
		},
		{
			covR3mac03Name:    "empty journal is empty",
			covR3mac03Aliases: map[string]bool{},
			covR3mac03Active:  map[string]bool{covR3mac03B: true},
			covR3mac03Want:    []string{},
		},
	}
	for _, covR3mac03Case := range covR3mac03Cases {
		t.Run(covR3mac03Case.covR3mac03Name, func(t *testing.T) {
			covR3mac03ResetDarwinPlatform(t, t.TempDir(), covR3mac03Case.covR3mac03Aliases, covR3mac03Case.covR3mac03Active)
			darwinPlatform.Lock()
			covR3mac03Got := darwinInactiveAddresses()
			darwinPlatform.Unlock()
			covR3mac03GotSet := map[string]bool{}
			for _, covR3mac03Address := range covR3mac03Got {
				if covR3mac03GotSet[covR3mac03Address] {
					t.Fatalf("inactive list duplicates %s: %v", covR3mac03Address, covR3mac03Got)
				}
				covR3mac03GotSet[covR3mac03Address] = true
			}
			if len(covR3mac03Got) != len(covR3mac03Case.covR3mac03Want) {
				t.Fatalf("inactive = %v, want set %v", covR3mac03Got, covR3mac03Case.covR3mac03Want)
			}
			for _, covR3mac03Want := range covR3mac03Case.covR3mac03Want {
				if !covR3mac03GotSet[covR3mac03Want] {
					t.Fatalf("inactive = %v, missing %s", covR3mac03Got, covR3mac03Want)
				}
			}
		})
	}
}
