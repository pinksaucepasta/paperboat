package filestorage

import "testing"

func TestLeftFilesAreSaidInWords(t *testing.T) {
	for want, left := range map[string]LeftError{
		"2,310 recordings and 12 waiting files are in the old storage. Copy them to the new one first, or they can't be opened.": {Recordings: 2310, Files: 12},
		"1 recording is in the old storage. Copy it to the new one first, or it can't be opened.":                                {Recordings: 1},
		"1,234,567 waiting files are in the old storage. Copy them to the new one first, or they can't be opened.":               {Files: 1234567},
		"2 recordings, 1 waiting file and 3 support files are in the old storage. Copy them to the new one first, or they can't be opened. " +
			"4 deletions still wait in the old storage. They are carried out before the change if the storage allows it, else their files stay there.": {Recordings: 2, Files: 1, SupportFiles: 3, Deletions: 4},
		"1 recording is in the old storage. Copy it to the new one first, or it can't be opened. " +
			"1 deletion still waits in the old storage. It is carried out before the change if the storage allows it, else its files stay there.": {Recordings: 1, Deletions: 1},
		"1 deletion could not be carried out in the old storage. If you go on, its files stay there.":     {Deletions: 1},
		"12 deletions could not be carried out in the old storage. If you go on, their files stay there.": {Deletions: 12},
	} {
		if got := left.Error(); got != want {
			t.Errorf("%+v: %q", left, got)
		}
	}
}
