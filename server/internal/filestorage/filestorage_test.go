package filestorage

import "testing"

func TestLeftFilesAreSaidInWords(t *testing.T) {
	for want, left := range map[string]LeftError{
		"2,310 recordings and 12 waiting files are in the old storage. Copy them to the new one first, or they can't be opened.": {2310, 12},
		"1 recording is in the old storage. Copy it to the new one first, or it can't be opened.":                                {1, 0},
		"1,234,567 waiting files are in the old storage. Copy them to the new one first, or they can't be opened.":               {0, 1234567},
	} {
		if got := left.Error(); got != want {
			t.Errorf("%+v: %q", left, got)
		}
	}
}
