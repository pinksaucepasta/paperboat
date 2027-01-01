//go:build !notices

// Package notices holds the licence texts of the third-party code linked into a release build.
// Release builds write notices.txt.gz with ./gen and build with -tags notices.
package notices

// Text is what `pb version --licenses` and `pbh version --licenses` print.
func Text() (string, error) {
	return "This build carries no licence texts; release builds do. The list of third-party code is in THIRD_PARTY_NOTICES.md of the source.\n", nil
}
