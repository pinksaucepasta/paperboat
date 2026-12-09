package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/autoupdate"
	"github.com/spf13/cobra"
)

type updateSettingsResult struct {
	AutomaticUpdates  bool       `json:"automatic_updates"`
	LocalTime         string     `json:"local_time"`
	TimeZone          string     `json:"time_zone"`
	NextMaintenanceAt *time.Time `json:"next_maintenance_at,omitempty"`
}

func updateSettingsCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "settings",
		Short: "View or change automatic update settings",
		Long: `Show or change this machine's automatic update schedule.

Official installations enable scheduled updates by default. Custom builds require
a fresh official installation before they can use updates. Scheduled updates
download and verify releases ahead of the maintenance time, then install at that time
using the machine's local clock. The default maintenance time is 04:00.

Disabling automatic updates keeps availability checks enabled but leaves
downloads and installation to manual commands. Manual update check, download,
and install commands remain available either way. These settings apply to the
machine, independently of the selected account.`,
		Example: `  pb update settings
  pb update settings --auto=false
  pb update settings --auto=true --time 22:15
  pb update settings --time 04:30 --json`,
		Args: commandArgs(cobra.NoArgs),
		RunE: actionUpdateSettings,
	}
	command.Flags().Bool("auto", false, "enable or disable scheduled downloads and installs")
	command.Flags().String("time", "", "set the machine-local daily update time (HH:MM)")
	command.Flags().Bool("json", false, "print JSON")
	return command
}

func actionUpdateSettings(command *cobra.Command, _ []string) error {
	autoChanged := command.Flags().Changed("auto")
	timeChanged := command.Flags().Changed("time")
	auto, err := command.Flags().GetBool("auto")
	if err != nil {
		return err
	}
	localTime, err := command.Flags().GetString("time")
	if err != nil {
		return err
	}

	if timeChanged {
		preflight := autoupdate.DefaultPreferences(false)
		preflight.LocalTime = localTime
		if err := preflight.Validate(); err != nil {
			return localArgumentError("time must use 24-hour HH:MM local time")
		}
	}

	if autoChanged || timeChanged {
		args := adminapi.UpdateSettingsArgs{}
		if autoChanged {
			args.Enabled = &auto
		}
		if timeChanged {
			args.LocalTime = localTime
		}
		raw, _ := json.Marshal(args)
		ctx, cancel := context.WithTimeout(command.Context(), 30*time.Second)
		_, err := adminDo(ctx, adminapi.Request{Op: adminapi.OpUpdateSettings, Args: raw})
		cancel()
		if err != nil {
			return err
		}
	}
	state, err := readRootUpdateState(command.Context())
	if err != nil {
		return err
	}
	if timeChanged && state.LocalTime != "" && state.LocalTime != localTime || autoChanged && state.Automatic != auto {
		return &adminclient.Refusal{Message: "The Paperboat service did not confirm the requested automatic update settings; run `pb update settings` to see them."}
	}
	settings := autoupdate.Preferences{Schema: autoupdate.PreferencesSchema, Enabled: state.Automatic, LocalTime: state.LocalTime}
	var next time.Time
	if state.NextMaintenanceAt != nil {
		next = *state.NextMaintenanceAt
	}
	result := updateSettingsCommandResult(settings, next)
	if updateJSON(command) {
		return json.NewEncoder(command.OutOrStdout()).Encode(map[string]any{
			"schema_version": "1.0",
			"ok":             true,
			"data":           result,
		})
	}
	return writeUpdateSettingsResult(command.OutOrStdout(), result)
}

func updateSettingsCommandResult(settings autoupdate.Preferences, next time.Time) updateSettingsResult {
	now := time.Now().In(time.Local)
	zone, _ := now.Zone()
	if zone == "" {
		zone = time.Local.String()
	}
	result := updateSettingsResult{
		AutomaticUpdates: settings.Enabled,
		LocalTime:        settings.LocalTime,
		TimeZone:         zone,
	}
	if settings.Enabled && !next.IsZero() {
		localNext := next.In(time.Local)
		result.NextMaintenanceAt = &localNext
	}
	return result
}

func writeUpdateSettingsResult(output io.Writer, result updateSettingsResult) error {
	if result.AutomaticUpdates {
		if _, err := fmt.Fprintf(output, "Automatic updates: On\nDaily time: %s %s\n", result.LocalTime, result.TimeZone); err != nil {
			return err
		}
		if result.NextMaintenanceAt != nil {
			if _, err := fmt.Fprintf(output, "Next maintenance: %s\n", result.NextMaintenanceAt.Format("Mon, Jan 2 at 15:04 MST")); err != nil {
				return err
			}
		} else if _, err := fmt.Fprintln(output, "Next maintenance: unavailable"); err != nil {
			return err
		}
		_, err := fmt.Fprintln(output, "Paperboat downloads and installs updates at this time.")
		return err
	}

	if _, err := fmt.Fprintf(output, "Automatic updates: Off\nDaily time: %s %s\nNext maintenance: not scheduled\n", result.LocalTime, result.TimeZone); err != nil {
		return err
	}
	_, err := fmt.Fprintln(output, "Availability checks continue; downloads and installs wait for manual action.")
	return err
}
