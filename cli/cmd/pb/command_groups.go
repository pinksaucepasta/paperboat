package main

import (
	"strings"

	"github.com/spf13/cobra"
)

// rootCommandGroups orders pb --help by what people come to do. A new command goes into one of these groups; a test
// refuses one that is in none.
var rootCommandGroups = []struct{ title, commands string }{
	{"Use your machines:", "ls connect ssh exec new session status scp sftp rsync service discover wake exit recordings machine environments"},
	{"Share and send:", "preview tunnel access send inbox domain port"},
	{"Set up:", "login logout auth env config switch team account recipe api-token policy mcp"},
	{"This computer:", "setup pair approve resolve trust update install uninstall reset set daemon"},
	{"When something is wrong:", "doctor bugreport ping whois wait relay edge version completion help"},
}

func groupRootCommands(root *cobra.Command) {
	group := map[string]string{}
	for _, entry := range rootCommandGroups {
		root.AddGroup(&cobra.Group{ID: entry.title, Title: entry.title})
		for _, name := range strings.Fields(entry.commands) {
			group[name] = entry.title
		}
	}
	root.SetHelpCommandGroupID(group["help"])
	root.SetCompletionCommandGroupID(group["completion"])
	for _, command := range root.Commands() {
		command.GroupID = group[command.Name()]
	}
}
