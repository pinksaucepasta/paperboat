package teamidentity

import (
	"context"
	"fmt"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// groupsChangedTx has the team's policy follow the provider's groups that it names, and tells the admins of one that is gone or,
// where a deny is about it, empty: such a rule must never stop working without them hearing of it. The caller holds the team's lock.
func (s *Service) groupsChangedTx(ctx context.Context, tx *db.Tx, team string) error {
	notices, err := teams.FollowProviderGroupsTx(ctx, tx, team)
	if err != nil {
		return err
	}
	for i, n := range notices {
		title, text := "A group in your access policy is empty", "Nobody is in the group “%s” any more, which a deny rule in the access policy of %s names. That rule stops nobody now."
		if n.Gone {
			title, text = "A group in your access policy is gone", "Your company’s sign-in provider no longer has the group “%s”, which the access policy of %s names. "+
				"Rules that allow it something give nobody anything now. Rules that deny it something go on for the people who were last in it. Take the group out of the policy file, or name another one."
		}
		if err = s.tellTx(ctx, tx, team, fmt.Sprintf("policy-group:%s:%d:%d", team, time.Now().UnixNano(), i), title, func(name string) string { return fmt.Sprintf(text, n.Name, name) }); err != nil {
			return err
		}
	}
	return nil
}
