// Package clidocs generates the man pages of a Cobra command tree: pb's and pbh's are the same
// pages in the same shape, from the same texts the commands print for --help.
package clidocs

import (
	"bytes"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/cobra/doc"
	"github.com/spf13/pflag"
)

// manItalics matches the \fI...\fP pairs Cobra's man converter makes from
// _underscore_ pairs in the texts: PAPERBOAT_BACKUP_TO_ would come out as
// PAPERBOAT_BACKUP\fITO\fP. The generated pages carry no italics.
var manItalics = regexp.MustCompile(`\\fI(.*?)\\fP`)

// manDate is the date field of a page's .TH line. The pages carry none: Cobra fills in today's when given none, which
// would change every page on every regeneration.
var manDate = regexp.MustCompile(`(?m)^(\.TH "[^"]*" "[^"]*" )"[^"]*"`)

// Generate renders one man page per available command of root, and the documentation site's one page for the tool. The
// returned map is keyed by slash path under the module's internal/manpages directory ("man/man1/pb-team-list.1"). A command whose description
// is too thin to stand alone is reported in the error, with its page still generated.
func Generate(root *cobra.Command, manual string) (map[string][]byte, error) {
	root.InitDefaultHelpCmd()
	root.InitDefaultCompletionCmd()
	files := map[string][]byte{}
	var short []string
	var page strings.Builder
	fmt.Fprintf(&page, "---\ntitle: \"%s commands\"\ndescription: \"Every %s command and option.\"\n---\n\n"+
		"{/* Generated from the commands' --help texts. Do not edit. */}\n", root.Name(), root.Name())
	var globals []string // read before the walk, which hides them while it is inside a command
	root.PersistentFlags().VisitAll(func(flag *pflag.Flag) {
		if !flag.Hidden {
			globals = append(globals, "--"+flag.Name)
		}
	})
	var visit func(*cobra.Command)
	visit = func(c *cobra.Command) {
		if c != root && (!c.IsAvailableCommand() || c.IsAdditionalHelpTopicCommand()) {
			return
		}
		if len(strings.Fields(c.Long)) < 25 {
			short = append(short, c.CommandPath()+" needs a substantive command description")
		}
		c.DisableAutoGenTag = true
		c.InitDefaultHelpFlag()
		// Cobra adds --version only when a command with Version set executes, so the
		// generator must add it too or a daemon-style reference omits the flag its
		// help shows.
		c.InitDefaultVersionFlag()
		if c.Long == "" {
			c.Long = c.Short
		}
		if c != root {
			// The global options are hidden below, so the page says they
			// apply here too and where they are documented.
			c.Long += fmt.Sprintf("\n\nGlobal options (%s) apply to this command too; see %s(1).", strings.Join(globals, ", "), root.Name())
		}
		// The root's persistent (global) options are documented once, on the
		// root page; repeating them under every subcommand adds pages without
		// adding information. A parent's own persistent flags still appear.
		if c != root {
			root.PersistentFlags().VisitAll(func(flag *pflag.Flag) { flag.Hidden = true })
		}
		name := strings.ReplaceAll(c.CommandPath(), " ", "-")
		var man bytes.Buffer
		restore := escapeManPlaceholders(c)
		manErr := doc.GenMan(c, &doc.GenManHeader{Section: "1", Source: "Paperboat", Manual: manual}, &man)
		restore()
		if manErr != nil {
			short = append(short, fmt.Sprintf("%s man page: %v", c.CommandPath(), manErr))
		} else {
			manPage := bytes.ReplaceAll(man.Bytes(), []byte("&lt;"), []byte("<"))
			manPage = bytes.ReplaceAll(manPage, []byte("&gt;"), []byte(">"))
			// A switch's default is off; spelling [=false] after every one is noise.
			manPage = bytes.ReplaceAll(manPage, []byte("[=false]"), nil)
			manPage = manItalics.ReplaceAll(manPage, []byte("$1"))
			manPage = manDate.ReplaceAll(manPage, []byte(`$1""`))
			if strings.Contains(c.Use, "<") && !bytes.Contains(manPage, []byte("<")) {
				short = append(short, c.CommandPath()+" man synopsis lost an argument placeholder")
			}
			files["man/man1/"+name+".1"] = manPage
			writeSection(&page, c)
		}
		for _, child := range c.Commands() {
			visit(child)
		}
		if c != root {
			root.PersistentFlags().VisitAll(func(flag *pflag.Flag) { flag.Hidden = false })
		}
	}
	visit(root)
	// Relative to a module's internal/manpages directory, like every other key.
	files["../../../docs/site/reference/"+root.Name()+".mdx"] = []byte(page.String())
	if len(short) > 0 {
		sort.Strings(short)
		return files, fmt.Errorf("%s", strings.Join(short, "\n"))
	}
	return files, nil
}

// writeSection adds one command to the site page. The texts are plain terminal
// text, so they stay in a code block, where MDX reads no <argument> as a tag.
func writeSection(page *strings.Builder, c *cobra.Command) {
	fmt.Fprintf(page, "\n## `%s`\n\n````text\n%s\n\nUsage:\n  %s\n", c.CommandPath(), strings.TrimSpace(c.Long), c.UseLine())
	if c.Example != "" {
		fmt.Fprintf(page, "\nExamples:\n%s\n", strings.TrimRight(c.Example, "\n"))
	}
	if flags := c.NonInheritedFlags().FlagUsages() + c.InheritedFlags().FlagUsages(); flags != "" {
		fmt.Fprintf(page, "\nOptions:\n%s", flags)
	}
	page.WriteString("````\n")
}

// Cobra's man converter treats unescaped <argument> as an HTML tag and drops
// it. Escape only for man generation; runtime help keeps the
// original human-readable spelling.
func escapeManPlaceholders(command *cobra.Command) func() {
	escape := func(value string) string {
		return strings.ReplaceAll(strings.ReplaceAll(value, "<", "&lt;"), ">", "&gt;")
	}
	use, shortText, long, example := command.Use, command.Short, command.Long, command.Example
	command.Use, command.Short, command.Long, command.Example = escape(use), escape(shortText), escape(long), escape(example)
	usages := map[*pflag.Flag]string{}
	collect := func(flag *pflag.Flag) {
		if _, seen := usages[flag]; !seen {
			usages[flag] = flag.Usage
			flag.Usage = escape(flag.Usage)
		}
	}
	command.Flags().VisitAll(collect)
	command.InheritedFlags().VisitAll(collect)
	return func() {
		command.Use, command.Short, command.Long, command.Example = use, shortText, long, example
		for flag, usage := range usages {
			flag.Usage = usage
		}
	}
}
