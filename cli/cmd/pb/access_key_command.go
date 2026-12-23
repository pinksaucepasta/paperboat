package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/spf13/cobra"
)

// accessKeyParameter carries a key in the link, for a sender that cannot set a header (the edge's accessKeyParameter).
const accessKeyParameter = "paperboat-access-token"

// accessKeyCommand manages the keys scripts and webhooks open a link with that is not open to anyone.
func accessKeyCommand(kind string) *cobra.Command {
	root := &cobra.Command{Use: "key", Short: "Manage access keys, for scripts and webhooks that can't sign in"}
	list := &cobra.Command{Use: "list <" + kind + ">", Short: "List access keys", Args: commandArgs(cobra.ExactArgs(1)),
		RunE: func(command *cobra.Command, args []string) error {
			link, err := keyedLinkOf(command, kind, args[0])
			if err != nil {
				return err
			}
			keys, err := link.client.AccessKeys(command.Context(), kind+"s", link.id)
			if err != nil {
				return err
			}
			if keys == nil {
				keys = []api.AccessKey{}
			}
			return tunnelOutput(command, map[string]any{"items": keys}, accessKeysText(kind, args[0], keys))
		}}
	create := &cobra.Command{Use: "create <" + kind + "> <name>", Short: "Create an access key and show it once", Args: commandArgs(cobra.ExactArgs(2)),
		RunE: func(command *cobra.Command, args []string) error {
			link, err := keyedLinkOf(command, kind, args[0])
			if err != nil {
				return err
			}
			key, err := link.client.CreateAccessKey(command.Context(), kind+"s", link.id, args[1])
			if err != nil {
				return err
			}
			webhook := link.url + "/?" + accessKeyParameter + "=" + key.Secret
			return tunnelOutput(command, struct {
				api.CreatedAccessKey
				WebhookURL string `json:"webhook_url"`
			}{key, webhook}, fmt.Sprintf("Access key %s: %s\nCopy it now. You won't see it again.\n\nFor a script:   curl -H 'Paperboat-Access-Token: %s' %s\nFor a webhook:  %s", key.Name, key.Secret, key.Secret, link.url, webhook))
		}}
	remove := &cobra.Command{Use: "delete <" + kind + "> <key>", Short: "Delete an access key, by name or ID", Args: commandArgs(cobra.ExactArgs(2)),
		RunE: func(command *cobra.Command, args []string) error {
			link, err := keyedLinkOf(command, kind, args[0])
			if err != nil {
				return err
			}
			keys, err := link.client.AccessKeys(command.Context(), kind+"s", link.id)
			if err != nil {
				return err
			}
			for _, key := range keys {
				if key.ID != args[1] && key.Name != args[1] {
					continue
				}
				if err := confirmMutation(command, "", "Delete the access key "+key.Name+"? Scripts and webhooks that use it stop working."); err != nil {
					return err
				}
				if err := link.client.DeleteAccessKey(command.Context(), kind+"s", link.id, key.ID); err != nil {
					return err
				}
				return tunnelOutput(command, map[string]string{"id": key.ID, "name": key.Name, "state": "deleted"}, "Deleted the access key "+key.Name)
			}
			return errors.New("there is no access key " + args[1] + "; `pb " + kind + " key list " + args[0] + "` shows them")
		}}
	remove.Flags().BoolP("yes", "y", false, "delete without asking")
	for _, command := range []*cobra.Command{list, create, remove} {
		command.SilenceUsage, command.SilenceErrors = true, true
		command.Flags().Bool("json", false, "print JSON")
		root.AddCommand(command)
	}
	return root
}

type keyedLink struct {
	client  *api.Client
	id, url string
}

func keyedLinkOf(command *cobra.Command, kind, selector string) (keyedLink, error) {
	ctx := command.Context()
	client, err := tunnelDependenciesOf(ctx).client(command)
	if err != nil {
		return keyedLink{}, err
	}
	if kind == "preview" {
		lease, err := client.GetPreviewLease(ctx, selector)
		return keyedLink{client, lease.ID, strings.TrimSuffix(lease.Endpoint, "/")}, err
	}
	id, err := tunnelDependenciesOf(ctx).resolve(ctx, client, selector)
	if err != nil {
		return keyedLink{}, err
	}
	tunnel, err := retryTunnelRead(ctx, func() (api.Tunnel, error) { return client.GetTunnelV1(ctx, id) })
	return keyedLink{client, id, strings.TrimSuffix(tunnel.StableEndpoint, "/")}, err
}

func accessKeysText(kind, link string, keys []api.AccessKey) string {
	if len(keys) == 0 {
		return "No access keys. Create one with `pb " + kind + " key create " + link + " <name>`."
	}
	lines := make([]string, len(keys))
	for i, key := range keys {
		state := "never used"
		if key.LastUsedAt != nil {
			state = "last used " + relativeTimestamp(*key.LastUsedAt)
		}
		if key.Stopped {
			state = "stopped: its creator can no longer manage this link"
		}
		lines[i] = key.ID + "\t" + key.Name + "\t" + state
	}
	return strings.Join(lines, "\n")
}
