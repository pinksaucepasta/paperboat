package tunnellease

import "testing"

func TestLeaseTargetHostHeaderValidation(t *testing.T) {
	for _, test := range []struct {
		target LeaseTarget
		ok     bool
	}{
		{LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000", HostHeader: "app.example.test"}, true},
		{LeaseTarget{Scheme: "h2c", Address: "127.0.0.1:3000", HostHeader: "localhost"}, true},
		{LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"}, true},
		{LeaseTarget{Scheme: "unix", Address: "/tmp/app.sock", HostHeader: "app.example.test"}, false},
		{LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000", HostHeader: "app.example.test:8080"}, false},
		{LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000", HostHeader: "http://app"}, false},
	} {
		if err := validateLeaseTarget(test.target); (err == nil) != test.ok {
			t.Errorf("%+v: err = %v, want ok = %v", test.target, err, test.ok)
		}
	}
}
