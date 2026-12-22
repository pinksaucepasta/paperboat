package dotenv

import (
	"reflect"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	text := "\ufeff# a comment\r\nPLAIN=one\r\n" +
		"export  EXPORTED = two words # note\n" +
		"HASH=a#b\n" +
		"EMPTY=\n" +
		"ONLY_COMMENT= # nothing\n" +
		"EQUALS=a=b==\n" +
		"SINGLE='it is \\n $RAW' # after\n" +
		"DOUBLE=\"line\\nnext \\\"q\\\" \\d\"\n" +
		"KEY=\"-----BEGIN-----\nabc=\n-----END-----\"\n" +
		"AFTER=ok\n" +
		"not a variable\n" +
		"LD_PRELOAD=x\n" +
		"1BAD=x\n" +
		"PLAIN=last\n" +
		"OPEN=\"never closed\n" +
		"END=1"
	variables, skipped, err := Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	want := []Variable{
		{"PLAIN", "last"}, {"EXPORTED", "two words"}, {"HASH", "a#b"}, {"EMPTY", ""}, {"ONLY_COMMENT", ""},
		{"EQUALS", "a=b=="}, {"SINGLE", `it is \n $RAW`}, {"DOUBLE", "line\nnext \"q\" \\d"},
		{"KEY", "-----BEGIN-----\nabc=\n-----END-----"}, {"AFTER", "ok"}, {"END", "1"},
	}
	if !reflect.DeepEqual(variables, want) {
		t.Fatalf("variables\n got %q\nwant %q", variables, want)
	}
	wantSkipped := []Skipped{
		{Line: 14, Reason: "not NAME=value"},
		{Line: 15, Name: "LD_PRELOAD", Reason: "name is reserved"},
		{Line: 16, Reason: "name must start with a letter or underscore"},
		{Line: 18, Reason: "the quote is not closed"},
	}
	if !reflect.DeepEqual(skipped, wantSkipped) {
		t.Fatalf("skipped\n got %+v\nwant %+v", skipped, wantSkipped)
	}
	if _, _, err := Parse(strings.Repeat("x", MaxBytes+1)); err == nil {
		t.Fatal("oversized text was read")
	}
}
