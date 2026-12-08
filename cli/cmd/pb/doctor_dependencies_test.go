package main

import "context"

func withDoctorDependencies(ctx context.Context, configure func(*doctorDependencies)) context.Context {
	return withDependencies(ctx, defaultDoctorDependencies, func(d *doctorDependencies) {
		d.guardNotExpected = func() bool { return false } // the test host's own layout never decides a check
		configure(d)
	})
}
