package configsync

// PlanRequest asks a machine what syncing one repository would be there, for its owner in the web console. It carries no
// credential: the control plane reads a provider's shared file itself (SharedConfig), and the machine reads a custom
// repository with the profile saved on it.
type PlanRequest struct {
	MachineName  string `json:"machine_name"`
	RepositoryID string `json:"repository_id"`
	// RepositoryName is what the config files call it.
	RepositoryName string `json:"repository_name"`
	CloneURL       string `json:"clone_url"`
	Branch         string `json:"branch"`
	Transport      string `json:"transport"`
	// Mode is the direction to set in the machine's own file; empty keeps what the files say.
	Mode         AssignmentMode `json:"mode,omitempty"`
	SharedConfig *SharedFile    `json:"shared_config,omitempty"`
	// TeamPolicy: the team's policy starts it (see RuntimeDescriptor.TeamPolicy).
	TeamPolicy bool `json:"team_policy,omitempty"`
	// ReadOnly: see RuntimeDescriptor.ReadOnly.
	ReadOnly bool `json:"read_only,omitempty"`
}

// Plan is the effective configuration the machine worked out from the shared file and its own.
type Plan struct {
	Revision         string         `json:"revision"`
	Mode             AssignmentMode `json:"mode"`
	AutomaticUpdates bool           `json:"automatic_updates"`
	PathRules        []PathRule     `json:"path_rules"`
}

// MaxPlanBytes bounds both documents: a shared file is at most 256 KiB, and JSON may escape every character of it.
const MaxPlanBytes = 2 << 20
