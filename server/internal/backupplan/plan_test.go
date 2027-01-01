package backupplan

import "testing"

func TestServerWithoutPbhNamesNoPlaceToChoose(t *testing.T) {
	for state, want := range map[string]string{Off: None, Unknown: None, On: On, Elsewhere: Elsewhere} {
		if got := (Plan{State: state}).WithoutPbh().State; got != want {
			t.Errorf("%s became %s, want %s", state, got, want)
		}
	}
}
