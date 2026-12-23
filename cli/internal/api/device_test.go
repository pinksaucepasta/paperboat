package api

import (
	"testing"
	"time"
)

func TestDeviceLoginDelayFollowsAHeldPollAtOnce(t *testing.T) {
	for _, tc := range []struct{ interval, took, want time.Duration }{
		{5 * time.Second, 200 * time.Millisecond, 5 * time.Second}, // not held: the server's interval
		{5 * time.Second, DeviceLoginWait + 200*time.Millisecond, 0},
		{15 * time.Second, DeviceLoginWait, 5 * time.Second}, // slowed down past the wait
	} {
		if got := DeviceLoginDelay(tc.interval, tc.took); got != tc.want {
			t.Errorf("interval %s, poll %s: %s, want %s", tc.interval, tc.took, got, tc.want)
		}
	}
}
