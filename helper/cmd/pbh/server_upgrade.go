package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/spf13/cobra"
)

// The rollout of a new server beside the serving one (containers.UpgradeRequest) is tuned by these flags; each
// defaults to its line in the settings file, then to containers.DefaultUpgrade.
func addUpgradeFlagsC(command *cobra.Command) {
	command.Flags().String("hold", "", "how long each traffic step of an upgrade lasts before the next (default "+containers.DefaultUpgrade.Hold.String()+"; "+installation.UpgradeHold+")")
	command.Flags().String("steps", "", "the traffic steps of an upgrade, percent of new clients, such as 5,25,50; 100% always follows (default 5,25,50; "+installation.UpgradeSteps+")")
	command.Flags().Bool("force", false, "upgrade without traffic steps: the new server takes every request as soon as it is ready")
	command.Flags().Bool("short-stop", false, "stop the server before the new one starts, on a machine without room for two; the old one comes back if the new one fails")
	command.Flags().Bool("schema-skew-ok", false, "a schema-skew check passed for going back to this older server on the database's newer schema")
}

// upgradeFromFlags is the rollout install asks for.
func upgradeFromFlags(src flagSource, setting func(string) string) (containers.UpgradeRequest, error) {
	return upgradeRequest(src.flagValue("hold"), src.flagValue("steps"), src.flagValue("force") == "true", src.flagValue("short-stop") == "true", setting)
}

// upgradeFromSettings is the rollout the settings file asks for.
func upgradeFromSettings() (containers.UpgradeRequest, error) {
	return upgradeRequest("", "", false, false, pbhSetting)
}

func upgradeRequest(hold, steps string, force, shortStop bool, setting func(string) string) (containers.UpgradeRequest, error) {
	r := containers.DefaultUpgrade
	r.Force = force
	r.Stop = shortStop
	if hold = firstNonEmpty(strings.TrimSpace(hold), strings.TrimSpace(setting(installation.UpgradeHold))); hold != "" {
		d, err := time.ParseDuration(hold)
		if err != nil {
			return r, usage("--hold takes a duration such as 2m or 30m")
		}
		r.Hold = d
	}
	if steps = firstNonEmpty(strings.TrimSpace(steps), strings.TrimSpace(setting(installation.UpgradeSteps))); steps != "" {
		r.Steps = nil
		for _, part := range strings.Split(steps, ",") {
			share, err := strconv.Atoi(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(part), "%")))
			if err != nil {
				return r, usage("--steps takes percentages such as 5,25,50")
			}
			r.Steps = append(r.Steps, share)
		}
	}
	if err := r.Validate(); err != nil {
		return r, usage(err.Error())
	}
	return r, nil
}

func firstNonEmpty(value, otherwise string) string {
	if value != "" {
		return value
	}
	return otherwise
}

// rollbackAllowed tells whether a server that knows the schema up to next.Image may serve a database at next.Database:
// only when every applied migration it predates is a pre-deployment one, which the serving image (serving) can tell.
func rollbackAllowed(next, serving containers.ServerSchema) bool {
	if next.Database <= next.Image {
		return true
	}
	if serving.Image < next.Database {
		return false // no image here knows the newest applied migrations
	}
	for _, version := range serving.PostDeploy {
		if version > next.Image && version <= next.Database {
			return false
		}
	}
	return true
}

// checkServerUpgrade runs before anything changes. The new server image checks its whole configuration with the new
// settings, as it would when it starts (paperboat-server schema). Going back to an older server is refused when the
// database holds a post-deployment migration it predates, unless a schema-skew check passed for the pair
// (the rule of the Compose rollout this replaced, deploy/rollout-server.py).
func checkServerUpgrade(in serverInstall, next containers.ServerSchema, serving func() (containers.ServerSchema, error)) error {
	if !in.existing || next.Database <= next.Image {
		return nil
	}
	current, err := serving()
	if err != nil {
		return withMessage("the serving server could not tell which migrations the database holds; nothing was changed", err)
	}
	if rollbackAllowed(next, current) {
		return nil
	}
	if in.schemaSkewOK {
		return nil
	}
	return skewRefusal{commandError(fmt.Sprintf("refused: the database is at migration %d and a post-deployment migration newer than %s (it knows up to %d) has run; "+
		"without a passing schema-skew check for this pair (then rerun with --schema-skew-ok) it may fail on that schema. "+
		"Nothing was changed; the current server keeps serving. Update to a newer release instead.", next.Database, in.config.Images.Server, next.Image))}
}

// serverRefusal is the operator's message for a failed configuration check, with the server's own last line.
func serverRefusal(err error) error {
	message, exit := "the new server refuses its configuration; nothing was changed", (*containers.ChildExit)(nil)
	if errors.As(err, &exit) && exit.LastLine != "" {
		message += ": " + exit.LastLine
	}
	return withMessage(message, err)
}
