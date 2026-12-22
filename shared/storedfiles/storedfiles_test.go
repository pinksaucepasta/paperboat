package storedfiles

import (
	"math"
	"testing"
)

func TestDeclaredIsTheNumberOfFilesAndTheirSize(t *testing.T) {
	files := []File{{Size: 1}, {Size: 2}}
	if !Declared(files, 2, 3) || Declared(files, 1, 3) || Declared(files, 2, 2) || Declared(files, 2, 4) {
		t.Fatal("the count or the size is not compared")
	}
	// Sizes that add up to 1 only after the sum runs over.
	if Declared([]File{{Size: math.MaxInt64}, {Size: math.MaxInt64}, {Size: 3}}, 3, 1) {
		t.Fatal("a sum that runs over matched")
	}
}
