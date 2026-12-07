package main

import (
	"errors"

	documentation "github.com/pinksaucepasta/paperboat/cli/docs"
	"github.com/spf13/cobra"
)

// This installer helper extracts only bundled data. It never downloads manuals
// or evaluates user preferences; installers pass --no-customization explicitly.
func manualInstallCommand() *cobra.Command {
	command := &cobra.Command{Use: "__man-pages", Hidden: true, Args: cobra.NoArgs}
	command.Flags().String("directory", "", "manual root containing man1")
	command.Flags().Bool("remove", false, "remove owned manual pages")
	command.RunE = func(c *cobra.Command, _ []string) error {
		directory, _ := c.Flags().GetString("directory")
		if directory == "" {
			return invocationError(errors.New("--directory is required"))
		}
		remove, _ := c.Flags().GetBool("remove")
		var err error
		if remove {
			err = documentation.Remove(directory)
		} else {
			err = documentation.Install(directory)
		}
		// Silent on success: pb install runs this under sudo with stdout on the user's
		// terminal, so printing the directory leaked a stray line into the installer.
		return err
	}
	return command
}
