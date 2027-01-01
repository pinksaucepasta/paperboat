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
	switch e.Kind {
	case AccessNoAccess:
		return "access ended: you may not use this workspace's variables on this computer. On your own computer a team's variables " +
			"need the team's key, `env_read` in its access policy and, where the team approves new machines, its approval of this one " +
			"(`pb team machine share`); on a team's computer they load where the policy lets you run commands. Ask a team admin"
	case AccessRemoved:
		return "access ended: this machine was removed"
	case AccessRevoked:
		return "access ended: this machine's session was revoked"
	}
	return "access ended: Paperboat no longer accepts this machine; run `pb doctor`"
}

// KnownAccessEndedKind reports whether kind is one the runtime sends.
func KnownAccessEndedKind(kind string) bool {
	switch kind {
	case AccessNoAccess, AccessRemoved, AccessRevoked, AccessUnauthorized:
		return true
	}
	return false
}
