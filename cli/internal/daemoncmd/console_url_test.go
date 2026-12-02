package daemoncmd

import (
	"context"
	"errors"
	"testing"
)

func TestCachedConsoleURLFetchesOnceAndKeepsLastGood(t *testing.T) {
	calls, fail := 0, true
	get := cachedConsoleURL(func(context.Context) (string, error) {
		calls++
		if fail {
			return "", errors.New("offline")
		}
		return "https://console.example.test/", nil
	})
	if got := get(context.Background()); got != "" {
		t.Fatalf("failed fetch gave %q", got)
	}
	fail = false
	if got := get(context.Background()); got != "https://console.example.test/" {
		t.Fatalf("got %q", got)
	}
	get(context.Background())
	if calls != 2 {
		t.Fatalf("fetch calls %d, want 2 (failure not cached, success cached)", calls)
	}
}
