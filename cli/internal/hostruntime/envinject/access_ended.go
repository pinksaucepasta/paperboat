package envinject

// ShellEnvironmentAccessEnded is the shell-environment error code for Paperboat's final refusal to
// deliver this machine's ENV; the error's "kind" says which. Unlike a pending delivery or an outage it
// is an answer: pb must not fall back to a local copy of the values.
const ShellEnvironmentAccessEnded = "environment_access_ended"

// Kinds of a final refusal, as the runtime types them from Paperboat's answer.
const (
	AccessNoAccess     = "no_access"    // 403 forbidden: not a member, or no access to this workspace's ENV
	AccessRemoved      = "removed"      // 404 not_found_or_forbidden: the machine was removed
	AccessRevoked      = "revoked"      // 400 invalid_grant: the machine's session was revoked
	AccessUnauthorized = "unauthorized" // the machine credential's renewal was refused after a 401
)

// AccessEndedError is Paperboat's final refusal to deliver ENV, as the runtime reports it to pb.
type AccessEndedError struct{ Kind string }

func (e *AccessEndedError) Error() string {
	text := "access ended (" + e.Kind + ")"
	if e.Kind == AccessNoAccess {
		text += ": you may not use this workspace's variables on this computer. A team's variables load on your own computer " +
			"with the team's key and `env_read`, and on a team's computer where the policy lets you run commands; ask a team admin"
	}
	return text
}

// KnownAccessEndedKind reports whether kind is one the runtime sends.
func KnownAccessEndedKind(kind string) bool {
	switch kind {
	case AccessNoAccess, AccessRemoved, AccessRevoked, AccessUnauthorized:
		return true
	}
	return false
}
