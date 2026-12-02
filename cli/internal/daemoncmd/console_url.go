package daemoncmd

import (
	"context"
	"sync"
	"time"
)

// consoleURLTTL bounds how often the local access page asks server discovery for the console address.
const consoleURLTTL = 30 * time.Minute

// cachedConsoleURL reads fetch at most once per TTL; a failed read is not cached and yields the last good value.
func cachedConsoleURL(fetch func(context.Context) (string, error)) func(context.Context) string {
	var mu sync.Mutex
	var value string
	var at time.Time
	return func(ctx context.Context) string {
		mu.Lock()
		defer mu.Unlock()
		if !at.IsZero() && time.Since(at) < consoleURLTTL {
			return value
		}
		fetched, err := fetch(ctx)
		if err != nil {
			return value
		}
		value, at = fetched, time.Now()
		return value
	}
}
