package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
	"github.com/spf13/cobra"
)

// teamInboxView is what waits for this account, with the senders' names.
type teamInboxView struct {
	pending []api.TeamInboxRequest
	sender  func(api.TeamInboxRequest) string
}

func actionHomeInbox(command *cobra.Command) error {
	client, err := homeDependenciesOf(command.Context()).backend(command)
	if err != nil {
		return err
	}
	account := signedInAccount(command).ID
	for {
		view, err := homeLoad(command, "Team Inbox", "Loading file requests", func(ctx context.Context) (teamInboxView, error) { return loadTeamInbox(ctx, client, &account) })
		if err != nil {
			return friendlyCommandError(err)
		}
		choice, err := chooseIn(command, selector.Options{Title: "Team Inbox", Subtitle: "Files teammates want to send you", Items: teamInboxItems(view), Empty: "Nothing is waiting for you."})
		if err != nil {
			return err
		}
		request := view.pending[slices.IndexFunc(view.pending, func(request api.TeamInboxRequest) bool { return request.RequestID == choice.ID })]
		err = answerInboxRequest(command, client, request, view.sender(request))
		if errors.Is(err, selector.ErrInterrupted) {
			return err
		}
		if err != nil && !interactiveCanceled(err) {
			if err := showHomeFailure(command, err); err != nil {
				return err
			}
		}
	}
}

func loadTeamInbox(ctx context.Context, client *api.Client, account *string) (teamInboxView, error) {
	if *account == "" {
		me, err := client.Me(ctx)
		if err != nil {
			return teamInboxView{}, err
		}
		*account = me.ID
	}
	requests, err := client.PendingTeamInboxRequests(ctx)
	if err != nil {
		return teamInboxView{}, err
	}
	pending := slices.DeleteFunc(requests, func(request api.TeamInboxRequest) bool {
		return request.RecipientAccount != *account || request.Status != "pending"
	})
	return teamInboxView{pending: pending, sender: inboxSenders(ctx, client, pending)}, nil
}

// inboxSenders names senders by email address; the requests carry only account IDs. A team whose members cannot be
// read leaves the ID.
func inboxSenders(ctx context.Context, client *api.Client, requests []api.TeamInboxRequest) func(api.TeamInboxRequest) string {
	teams := map[string]bool{}
	names := map[string]string{}
	var mu sync.Mutex
	var wait sync.WaitGroup
	for _, request := range requests {
		if request.TeamID == "" || teams[request.TeamID] {
			continue
		}
		teams[request.TeamID] = true
		wait.Go(func() {
			members, err := client.ListTeamMembers(ctx, request.TeamID)
			if err != nil {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			for _, member := range members {
				names[member.AccountID] = firstNonEmpty(member.Email, member.DisplayName)
			}
		})
	}
	wait.Wait()
	return func(request api.TeamInboxRequest) string {
		return firstNonEmpty(names[request.SenderAccount], request.SenderAccount)
	}
}

func teamInboxItems(view teamInboxView) []selector.Item {
	items := make([]selector.Item, len(view.pending))
	for i, request := range view.pending {
		items[i] = selector.Item{ID: request.RequestID, Title: inboxFilesSummary(request), Description: "from " + view.sender(request) + " · expires " + relativeTimestamp(request.ExpiresAt)}
	}
	return items
}

// inboxFilesSummary names the files as far as they are known: "report.pdf and 2 more, 4.1 MB".
func inboxFilesSummary(request api.TeamInboxRequest) string {
	if summary, sealed := sealedFilesSummary(request); sealed {
		return summary
	}
	if len(request.Files) == 0 {
		return "No files"
	}
	var total int64
	for _, file := range request.Files {
		total += file.Size
	}
	name := request.Files[0].Basename
	if more := len(request.Files) - 1; more > 0 {
		name += fmt.Sprintf(" and %d more", more)
	}
	return name + ", " + transferSize(total)
}

func answerInboxRequest(command *cobra.Command, client *api.Client, request api.TeamInboxRequest, sender string) error {
	lines := make([]string, len(request.Files))
	for i, file := range request.Files {
		lines[i] = fmt.Sprintf("%s\n  %s · SHA-256 %s", file.Basename, transferSize(file.Size), file.SHA256)
	}
	if len(lines) == 0 {
		lines = []string{inboxFilesSummary(request)}
	}
	destination := firstNonEmpty(request.DestinationMachineName, "this computer")
	for {
		action, err := chooseHomeActionIn(command, "Files from "+sender, inboxFilesSummary(request), []selector.Item{
			{ID: "approve", Title: "Accept", Description: "Save them in the Inbox of " + destination},
			{ID: "decline", Title: "Decline", Description: "Nothing is received"},
			{ID: "details", Title: "Details", Description: "Every name, size and SHA-256"},
		})
		if err != nil {
			return err
		}
		if action.ID == "details" {
			if err := showHomeText(command, "Files from "+sender, strings.Join(lines, "\n")); err != nil {
				return err
			}
			continue
		}
		// The command refuses names this computer cannot store and records which machine receives the files.
		return runHomeResult(command, []string{"inbox", action.ID, request.RequestID, "--generation", fmt.Sprint(request.DecisionGeneration)})
	}
}
