package service

import (
	"context"
	"slices"
	"strings"
	"testing"
)

type unitStateRunner struct {
	state string
	ran   []string
}

func (r *unitStateRunner) Run(_ context.Context, _ string, arguments ...string) error {
	r.ran = append(r.ran, strings.Join(arguments, " "))
	return nil
}

func (r *unitStateRunner) Output(context.Context, string, ...string) (string, error) {
	return r.state + "\n", nil
}

// An update must not undo the owner's `systemctl disable`, yet still runs the new version.
func TestReplacingADisabledUnitDoesNotEnableIt(t *testing.T) {
	for _, test := range []struct {
		state     string
		upgrading bool
		enables   bool
	}{{"disabled", true, false}, {"enabled", true, true}, {"disabled", false, true}} {
		runner := &unitStateRunner{state: test.state}
		controller := SystemdController{Runner: runner, Unit: "paperboatd.service", KeepDisabled: true}
		if err := controller.Apply(context.Background(), "", test.upgrading); err != nil {
			t.Fatal(err)
		}
		if got := slices.Contains(runner.ran, "enable --now paperboatd.service"); got != test.enables {
			t.Errorf("%+v ran %v", test, runner.ran)
		}
		if test.upgrading && !slices.Contains(runner.ran, "restart paperboatd.service") {
			t.Errorf("%+v did not restart: %v", test, runner.ran)
		}
	}
}
