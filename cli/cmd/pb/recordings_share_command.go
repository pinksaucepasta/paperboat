package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/recording"
	wire "github.com/pinksaucepasta/paperboat/shared/recording"
	"github.com/pinksaucepasta/paperboat/shared/viewerallow"
	"github.com/spf13/cobra"
)

// defaultShareTTL is how long a new link works when nobody says, as in the console.
const defaultShareTTL = 7 * 24 * time.Hour

// recordingsShareCommand declares `pb recordings share`: the link of one recording, for anyone, for chosen people or for the team.
func recordingsShareCommand() *cobra.Command {
	share := &cobra.Command{Use: "share <recording-id>", Short: "Share a recording by link, or show and change its link", Args: commandArgs(cobra.ExactArgs(1)), RunE: actionRun(recordingsShare)}
	share.Flags().SortFlags = false
	share.Flags().Bool("public", false, "let anyone with the link open it")
	share.Flags().Bool("team", false, "let the members of the recording's team open it, after signing in")
	share.Flags().StringSlice(viewerAllowFlag, nil, "let these people open it, after signing in: email addresses or *@domain (comma-separated or repeatable)")
	share.Flags().StringSlice("remove", nil, "take these people off the list (comma-separated or repeatable)")
	share.Flags().Duration("ttl", defaultShareTTL, "how long the link works, such as 24h; 0 for until you stop it")
	share.Flags().Bool("json", false, "print JSON")
	share.MarkFlagsMutuallyExclusive("public", viewerAllowFlag)
	share.MarkFlagsMutuallyExclusive("public", "remove")
	share.MarkFlagsMutuallyExclusive("team", "public")
	share.MarkFlagsMutuallyExclusive("team", viewerAllowFlag)
	share.MarkFlagsMutuallyExclusive("team", "remove")
	stop := &cobra.Command{Use: "stop <recording-id>", Short: "Stop sharing a recording", Args: commandArgs(cobra.ExactArgs(1)), RunE: actionRun(recordingsShareStop)}
	stop.Flags().Bool("json", false, "print JSON")
	share.AddCommand(stop)
	return share
}

// sharedLink is a recording's share as pb recordings share prints it.
type sharedLink struct {
	RecordingID   string   `json:"recording_id"`
	Link          string   `json:"link"`
	AllowedEmails []string `json:"allowed_emails"`
	wire.ShareStatus
}

func (l sharedLink) text() string {
	who, ends := "anyone with the link", "when you stop it: pb recordings share stop "+l.RecordingID
	switch l.Audience {
	case wire.ShareEmails:
		who = strings.Join(l.AllowedEmails, ", ") + ", after signing in"
	case wire.ShareTeam:
		who = "members of its team, after signing in"
	}
	if l.ExpiresAt != nil {
		ends = l.ExpiresAt.Local().Format("2006-01-02 15:04 MST")
	}
	return l.Link + "\nWho can open it: " + who + "\nEnds: " + ends + "\nViewers see everything shown in the recording."
}

func recordingsShare(c *command.Context) error {
	id := c.Args().First()
	if !wire.ValidRecordingID(id) {
		return localArgumentError("not a recording id; see `pb recordings list`")
	}
	parent, ok := c.Context.Value(confirmationCommandKey{}).(*cobra.Command)
	if !ok {
		return errors.New("sharing requires CLI command context")
	}
	change, err := shareChangeOf(parent)
	if err != nil {
		return err
	}
	client, err := backendClient(c)
	if err != nil {
		return err
	}
	state, err := client.RecordingShareState(c.Context, id)
	if err != nil {
		return shareFailure("its sharing could not be read", err)
	}
	if change.audience == wire.ShareTeam && wire.IsPersonalScope(state.TeamID) {
		return localArgumentError("this recording is your own, not a team's; say who can open it: --allow EMAIL, or --public for anyone with the link")
	}
	if err := change.apply(state.Share); err != nil {
		return err
	}
	// The key first: without it there is no link to print, so nothing is changed either.
	key, err := openRecordingKey(c, parent, wire.Replay{TeamID: state.TeamID, KeyGeneration: state.KeyGeneration, ViewerKey: state.ViewerKey, Chain: state.Chain})
	if err != nil {
		return shareFailure("the recording key could not be opened", err)
	}
	defer clear(key)
	configuration, err := client.ClientConfiguration(c.Context)
	if err != nil {
		return shareFailure("the console's address could not be read", err)
	}
	share, secret, err := saveShare(c, client, id, state, change, key)
	if err != nil {
		return shareFailure("the link could not be saved", err)
	}
	out := sharedLink{RecordingID: id, Link: strings.TrimRight(configuration.ConsoleURL, "/") + wire.SharePath + share.ID + "#" + secret, AllowedEmails: share.AllowedEmails, ShareStatus: share.ShareStatus}
	if c.Bool("json") {
		return writeCLIJSON(c.Writer, out)
	}
	_, err = fmt.Fprintln(c.Writer, out.text())
	return err
}

// shareFailure names the step a share failed at, unless the failure already has its own message (an answer of Paperboat,
// a usage error, no network, a cancellation).
func shareFailure(step string, err error) error {
	if classifyCommandFailure(err).kind != commandUnexpected {
		return err
	}
	return &recordingFailure{step: "The recording could not be shared because " + step, cause: err}
}

// shareChange is what the flags ask of a share: who opens it ("" as it is) and until when (nil as it is).
type shareChange struct {
	audience    string
	add, remove []string
	emails      []string
	ttl         *int64
}

func shareChangeOf(command *cobra.Command) (shareChange, error) {
	var out shareChange
	var err error
	if out.add, err = accessListFlag(command, viewerAllowFlag); err != nil {
		return out, err
	}
	if out.remove, err = accessListFlag(command, "remove"); err != nil {
		return out, err
	}
	if public, _ := command.Flags().GetBool("public"); public {
		out.audience = wire.SharePublic
	} else if team, _ := command.Flags().GetBool("team"); team {
		out.audience = wire.ShareTeam
	} else if len(out.add)+len(out.remove) > 0 {
		out.audience = wire.ShareEmails
	}
	if command.Flags().Changed("ttl") {
		ttl, err := command.Flags().GetDuration("ttl")
		seconds := int64(ttl / time.Second)
		if err != nil || ttl < 0 || ttl%time.Second != 0 || !wire.ValidShareTTL(seconds) {
			return out, localArgumentError("--ttl is 5m to 8760h, or 0 for until you stop it")
		}
		out.ttl = &seconds
	}
	return out, nil
}

// apply works out the list on top of the live share's (nil: not shared yet).
func (s *shareChange) apply(live *wire.Share) error {
	if live == nil {
		if s.ttl == nil {
			s.ttl = new(int64(defaultShareTTL / time.Second))
		}
		if s.audience == "" || len(s.remove) > 0 {
			return localArgumentError("this recording is not shared; say who can open it: --allow EMAIL, --team for its team, or --public for anyone with the link")
		}
	} else if s.audience == wire.ShareEmails {
		s.emails = slices.Clone(live.AllowedEmails)
	}
	for _, entry := range s.remove {
		index := slices.Index(s.emails, entry)
		if index < 0 {
			return localArgumentError(entry + " is not on the list")
		}
		s.emails = slices.Delete(s.emails, index, index+1)
	}
	for _, entry := range s.add {
		if !slices.Contains(s.emails, entry) {
			s.emails = append(s.emails, entry)
		}
	}
	if s.audience == wire.ShareEmails && len(s.emails) == 0 {
		return localArgumentError("this is the last person on the list; stop sharing instead: `pb recordings share stop`")
	}
	if len(s.emails) > viewerallow.MaxEntries {
		return localArgumentError(fmt.Sprintf("a list holds at most %d entries", viewerallow.MaxEntries))
	}
	return nil
}

// saveShare makes the share, or changes the live one, and returns it with its link's secret.
func saveShare(c *command.Context, client *api.Client, id string, state wire.ShareState, change shareChange, key []byte) (wire.Share, string, error) {
	if state.Share != nil {
		secret, err := recording.OpenShareSecret(key, id, state.KeyGeneration, state.Share.SecretSealed)
		if err != nil {
			return wire.Share{}, "", localArgumentError("this share's link failed verification: stop sharing with `pb recordings share stop " + id + "`, then share again")
		}
		share := *state.Share
		if change.audience != "" || change.ttl != nil {
			share, err = client.UpdateRecordingShare(c.Context, id, wire.ShareUpdate{Audience: change.audience, AllowedEmails: change.emails, TTLSeconds: change.ttl})
		}
		return share, recording.EncodeShareSecret(secret), err
	}
	name, _ := recording.OpenName(key, id, state.KeyGeneration, state.NameSealed)
	ran, _ := recording.OpenCommand(key, id, state.KeyGeneration, state.CommandSealed)
	secret, keys, err := recording.NewShare(key, id, state.KeyGeneration, state.KeySealed, recording.ShareName(name, ran))
	if err != nil {
		return wire.Share{}, "", fmt.Errorf("the recording's key could not be opened: %w", err)
	}
	share, err := client.CreateRecordingShare(c.Context, id, wire.ShareCreate{Audience: change.audience, AllowedEmails: change.emails, TTLSeconds: *change.ttl, ShareKeys: keys})
	return share, recording.EncodeShareSecret(secret), err
}

func recordingsShareStop(c *command.Context) error {
	id := c.Args().First()
	if !wire.ValidRecordingID(id) {
		return localArgumentError("not a recording id; see `pb recordings list`")
	}
	client, err := backendClient(c)
	if err != nil {
		return err
	}
	if err := client.StopRecordingShare(c.Context, id); err != nil {
		return err
	}
	if c.Bool("json") {
		return writeCLIJSON(c.Writer, map[string]any{"recording_id": id, "stopped": true})
	}
	_, err = fmt.Fprintf(c.Writer, "Stopped sharing %s. Its link no longer opens.\n", id)
	return err
}
