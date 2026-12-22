package lazyre

import "testing"

func TestPatternIsCompiledAtItsFirstUse(t *testing.T) {
	previous := inTest
	inTest = false
	defer func() { inTest = previous }()
	r := New(`^a+$`)
	if r.rx != nil {
		t.Fatal("compiled before its first use")
	}
	if !r.MatchString("aaa") || r.MatchString("b") || r.String() != `^a+$` {
		t.Fatal("the pattern does not match as regexp does")
	}
}

func TestBadPatternFailsAtOnceInTests(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("a bad pattern was accepted in a test binary")
		}
	}()
	New(`(`)
}
