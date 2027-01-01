package emailpolicy

import (
	"errors"
	"testing"
)

func TestCheckRefusesAStarForEveryoneAtACompany(t *testing.T) {
	if _, err := Check("*@company.example.test"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("got %v, want ErrInvalid", err)
	}
	if got, err := Check(" Ana+x@Company.example.test"); err != nil || got != "ana+x@company.example.test" {
		t.Fatalf("got %q, %v", got, err)
	}
}
