package activity

import "testing"

// A cell that a spreadsheet would read as a formula is quoted, also after leading spaces, tabs or line breaks.
func TestCSVSafeQuotesFormulaCells(t *testing.T) {
	for in, want := range map[string]string{
		"=1+1": "'=1+1", "+1": "'+1", "-1": "'-1", "@SUM(A1)": "'@SUM(A1)", "\tx": "'\tx", "\rx": "'\rx",
		" =cmd": "' =cmd", "  +1": "'  +1", "\t=1": "'\t=1", "\n@x": "'\n@x", " \t -2": "' \t -2",
		"": "", "plain": "plain", " plain": " plain", "a=b": "a=b", "   ": "   ", "id-1": "id-1",
	} {
		if got := CSVSafe([]string{in})[0]; got != want {
			t.Errorf("CSVSafe(%q) = %q, want %q", in, got, want)
		}
	}
}
