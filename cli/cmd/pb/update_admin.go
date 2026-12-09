package main

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/spf13/cobra"
)

// adminUpdate asks paperboatd to update now (OpUpdateNow: it finds, verifies and installs the signed release; no
// path, URL or version comes from the caller) or for its last update result (OpUpdateState), and prints the answer.
func adminUpdate(command *cobra.Command, op adminapi.Op, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(command.Context(), timeout)
	defer cancel()
	response, err := adminDo(ctx, adminapi.Request{Op: op})
	if err != nil {
		return err
	}
	if asJSON, _ := command.Flags().GetBool("json"); asJSON {
		var result any = map[string]any{}
		if len(response.Result) > 0 {
			if err := json.Unmarshal(response.Result, &result); err != nil {
				return fmt.Errorf("the Paperboat service sent an update result this pb cannot read: %w", err)
			}
		}
		return writeCLIJSON(command.OutOrStdout(), result)
	}
	_, err = fmt.Fprintln(command.OutOrStdout(), updateResultSentence(op, response.Result))
	return err
}

// updateResultSentence prints the service's own message when it sent one.
func updateResultSentence(op adminapi.Op, raw json.RawMessage) string {
	var result struct {
		Message string `json:"message"`
		Version string `json:"version"`
	}
	_ = json.Unmarshal(raw, &result)
	switch {
	case result.Message != "":
		return result.Message
	case op == adminapi.OpUpdateNow:
		return "Paperboat checked for the signed release; run `pb update status` to see the result."
	case result.Version != "":
		return "Paperboat " + result.Version
	default:
		return "Paperboat has no update result yet."
	}
}
