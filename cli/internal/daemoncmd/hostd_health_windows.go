//go:build windows

package daemoncmd

// installedHostdTarget: only a paired installation has a host service. Its installation record is readable by the
// operator account.
func installedHostdTarget() (hostdTarget, error) {
	// TODO(l9-p3): PaperboatHostd is gone; the host child's health is paperboatd's admin status.
	return hostdTarget{installed: func() bool { return false }}, nil
}
