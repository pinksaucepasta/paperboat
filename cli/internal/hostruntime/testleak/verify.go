package testleak

import (
	"testing"

	"go.uber.org/goleak"
)

// stdlibDNS: the stdlib DNS singleflight worker detaches its query onto a never-expiring context, so
// under load a slow answer can still be in flight at the leak check. Only that top frame is ignored.
var stdlibDNS = goleak.IgnoreTopFunction("net.(*Resolver).lookupIPAddr.func2")

// Check fails t at cleanup when the test leaves a goroutine that was not running when Check was called. Every
// goroutine leak check in the module goes through it, so the one known stdlib exception is written once.
func Check(t testing.TB, extra ...goleak.Option) {
	t.Helper()
	baseline := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, append([]goleak.Option{baseline, stdlibDNS}, extra...)...) })
}
