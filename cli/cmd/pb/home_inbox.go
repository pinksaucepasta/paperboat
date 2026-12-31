package main

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/selector"
	"github.com/spf13/cobra"
)

func actionHomeInbox(command *cobra.Command) error {
	client, err := homeDependenciesOf(command.Context()).backend(command)
	if err != nil {
		return err
	}
	account := signedInAccount(command).ID
	return listScreen[[]api.TeamInboxRequest]{
		id: "inbox", title: "Team Inbox", detail: "Loading file requests", pick: true,
		load: func(ctx context.Context) ([]api.TeamInboxRequest, error) { return loadTeamInbox(ctx, client, &account) },
		menu: func(pending []api.TeamInboxRequest) selector.Options {
			return selector.Options{Title: "Team Inbox", Subtitle: "Files teammates want to send you", Items: teamInboxItems(pending), Empty: "Nothing is waiting for you. Files a teammate wants to send you show up here."}
		},
		act: func(pending []api.TeamInboxRequest, selection selector.Result) error {
			request := pending[slices.IndexFunc(pending, func(request api.TeamInboxRequest) bool { return request.RequestID == selection.Item.ID })]
			return answerInboxRequest(command, client, request)
		},
	}.run(command)
}

func loadTeamInbox(ctx context.Context, client *api.Client, account *string) ([]api.TeamInboxRequest, error) {
	if *account == "" {
		me, err := client.Me(ctx)
		if err != nil {
			return nil, err
		}
		*account = me.ID
	}
	unscoped, err := client.ForWorkspace("")
	if err != nil {
		return nil, err
	}
	requests, err := unscoped.PendingTeamInboxRequests(ctx)
	if err != nil {
		return nil, err
	}
	pending := slices.DeleteFunc(requests, func(request api.TeamInboxRequest) bool {
		return request.RecipientAccount != *account || request.Status != "pending"
	})
	nameRequests(ctx, client, pending)
	return pending, nil
}

func teamInboxItems(pending []api.TeamInboxRequest) []selector.Item {
	items := make([]selector.Item, len(pending))
	for i, request := range pending {
		items[i] = selector.Item{ID: request.RequestID, Title: inboxFilesSummary(request), Description: "from " + request.SenderName + " · expires " + relativeTimestamp(request.ExpiresAt)}
	}
	return items
}

// inboxFilesSummary names the files as far as they are known: "report.pdf and 2 more, 4.1 MB".
func inboxFilesSummary(request api.TeamInboxRequest) string {
	if request.FilesDiffer {
		return fmt.Sprintf("%d file%s, %s declared, but the file list differs", request.FileCount, plural(request.FileCount), transferSize(request.TotalBytes))
	}
	if len(request.Files) == 0 {
		return unnamedFilesSummary(request)
	}
	name := request.Files[0].Basename
	if more := len(request.Files) - 1; more > 0 {
		name += fmt.Sprintf(" and %d more", more)
	}
	return name + ", " + transferSize(request.TotalBytes)
}

func answerInboxRequest(command *cobra.Command, client *api.Client, request api.TeamInboxRequest) error {
	lines := make([]string, len(request.Files))
	for i, file := range request.Files {
		lines[i] = fmt.Sprintf("%s\n  %s · SHA-256 %s", file.Basename, transferSize(file.Size), file.SHA256)
	}
	if len(lines) == 0 {
		lines = []string{inboxFilesSummary(request)}
	}
	destination := firstNonEmpty(request.DestinationMachineName, "this computer")
	for {
		action, err := chooseHomeActionIn(command, "Files from "+request.SenderName, inboxFilesSummary(request), []selector.Item{
			{ID: "approve", Title: "Accept", Description: "Save them in the Inbox of " + destination},
			{ID: "decline", Title: "Decline", Description: "Nothing is received"},
			{ID: "details", Title: "Details", Description: "Every name, size and SHA-256"},
		})
		if err != nil {
			return err
		}
		if action.ID == "details" {
			if err := showHomeText(command, "Files from "+request.SenderName, strings.Join(lines, "\n")); err != nil {
				return err
			}
			continue
		}
		// The command refuses names this computer cannot store and records which machine receives the files.
		return runHomeResult(command, []string{"inbox", action.ID, request.RequestID, "--generation", fmt.Sprint(request.DecisionGeneration)})
	}
}
