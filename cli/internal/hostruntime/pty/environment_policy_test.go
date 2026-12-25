package pty

import (
	"fmt"
	"strings"
	"testing"
)

// Three full places of variables and the owner's own environment start a process; the number of them has no limit.
func TestEnvironmentPolicyTakesThreeFullPlaces(t *testing.T) {
	environment := []string{"PATH=/usr/bin"}
	for i := range 3000 {
		environment = append(environment, fmt.Sprintf("VAR_%04d=%s", i, strings.Repeat("v", 240)))
	}
	if !validEnvironment(environment) {
		t.Fatal("3,000 variables of 750 KB were refused")
	}
	for i := range MaximumProcessEnvironmentBytes/32767 + 1 {
		environment = append(environment, fmt.Sprintf("BIG_%d=%s", i, strings.Repeat("v", 32767)))
	}
	if validEnvironment(environment) {
		t.Fatal("an environment over the bound was accepted")
	}
}
