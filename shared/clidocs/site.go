package clidocs

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// siteDir is the documentation site's reference folder, relative to a module's internal/manpages directory.
const siteDir = "../../../docs/site/reference/"

// site collects the documentation site's pages: the tool's overview and one page per first-level command, which also
// holds that command's subcommands.
type site struct {
	root     *cobra.Command
	overview string
	commands strings.Builder // the overview's table of commands
	page     map[string]*strings.Builder
}

func newSite(root *cobra.Command) *site {
	s := &site{root: root, page: map[string]*strings.Builder{}}
	s.overview = front(root.Name()+" commands", "What "+root.Name()+" can do, and the options every command takes.") + section(root)
	return s
}

func front(title, description string) string {
	return fmt.Sprintf("---\ntitle: %q\ndescription: %q\n---\n\n{/* Generated from the commands' --help texts. Do not edit. */}\n", title, description)
}

// add writes one command; the walk visits a command before its subcommands.
func (s *site) add(c *cobra.Command) {
	path := strings.Fields(c.CommandPath())
	if len(path) == 1 {
		return
	}
	page := s.page[path[1]]
	if page == nil {
		page = &strings.Builder{}
		s.page[path[1]] = page
		page.WriteString(front(c.CommandPath(), c.Short))
		fmt.Fprintf(&s.commands, "| [`%s`](/reference/%s/%s) | %s |\n", c.CommandPath(), path[0], path[1], strings.ReplaceAll(prose(c.Short), "|", "\\|"))
	} else {
		// The page's title names the command itself; its subcommands are headings, at most three deep.
		fmt.Fprintf(page, "\n%s %s\n", strings.Repeat("#", min(len(path)-1, 4)), c.CommandPath())
	}
	page.WriteString(section(c))
}

// pages returns the pages by file name below the reference folder.
func (s *site) pages() map[string]string {
	name := s.root.Name()
	pages := map[string]string{name + ".mdx": s.overview + "\n## Commands\n\n| Command | What it does |\n|---|---|\n" + s.commands.String()}
	for command, page := range s.page {
		pages[name+"/"+command+".mdx"] = page.String()
	}
	return pages
}

// section is one command's description, usage, examples and options.
func section(c *cobra.Command) string {
	var out strings.Builder
	out.WriteString("\n" + prose(c.Long) + "\n\n```sh\n" + c.UseLine() + "\n```\n")
	if c.Example != "" {
		out.WriteString("\n**Examples**\n\n```sh\n" + dedent(c.Example) + "\n```\n")
	}
	var options strings.Builder
	option := func(flag *pflag.Flag) {
		// The overview lists the options every command takes.
		if flag.Hidden || flag.Name == "help" || c.HasParent() && c.Root().PersistentFlags().Lookup(flag.Name) == flag {
			return
		}
		value, usage := pflag.UnquoteUsage(flag)
		name := "--" + flag.Name
		if flag.Shorthand != "" {
			name = "-" + flag.Shorthand + ", " + name
		}
		if value == "string" || value == "strings" || value == "stringArray" {
			value = "value"
		}
		if value != "" {
			name += " <" + value + ">"
		}
		fmt.Fprintf(&options, "- `%s`: %s", name, prose(usage))
		if !slices.Contains([]string{"", "false", "0", "0s", "[]"}, flag.DefValue) && !strings.Contains(usage, "default") {
			fmt.Fprintf(&options, " (default `%s`)", flag.DefValue)
		}
		options.WriteString("\n")
	}
	c.NonInheritedFlags().VisitAll(option)
	c.InheritedFlags().VisitAll(option)
	if options.Len() > 0 {
		out.WriteString("\n**Options**\n\n" + options.String())
	}
	return out.String()
}

// verbatim matches what reads better as code in a sentence: code already marked, options and setting names.
var verbatim = regexp.MustCompile("`[^`\n]*`|--[a-z][a-z0-9-]*|\\b[A-Z][A-Z0-9]*_[A-Z0-9_]+")

// mdxEscaper keeps characters that Markdown or MDX would read as markup.
var mdxEscaper = strings.NewReplacer("<", "&lt;", ">", "&gt;", "{", "&#123;", "}", "&#125;", "*", "\\*", "_", "\\_", "[", "\\[", "]", "\\]", "$", "\\$")

// prose turns terminal help text into MDX: indented lines are terminal text and become a code block, the rest stays prose.
func prose(text string) string {
	var out, block []string
	flush := func() {
		if len(block) > 0 {
			out = append(out, "", "```text", dedent(strings.Join(block, "\n")), "```", "")
			block = nil
		}
	}
	list := false
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		if strings.HasPrefix(line, " ") && !list {
			block = append(block, line)
			continue
		}
		flush()
		if line == "" {
			list = false
		} else if strings.HasPrefix(line, "- ") {
			list = true
		}
		out = append(out, sentence(line))
	}
	flush()
	return strings.TrimSpace(regexp.MustCompile(`\n{3,}`).ReplaceAllString(strings.Join(out, "\n"), "\n\n"))
}

func sentence(line string) string {
	var out strings.Builder
	end := 0
	for _, at := range verbatim.FindAllStringIndex(line, -1) {
		out.WriteString(mdxEscaper.Replace(line[end:at[0]]) + "`" + strings.Trim(line[at[0]:at[1]], "`") + "`")
		end = at[1]
	}
	return out.String() + mdxEscaper.Replace(line[end:])
}

// dedent removes the indentation all lines share.
func dedent(text string) string {
	lines := strings.Split(strings.Trim(text, "\n"), "\n")
	shared := -1
	for _, line := range lines {
		if indent := len(line) - len(strings.TrimLeft(line, " ")); strings.TrimSpace(line) != "" && (shared < 0 || indent < shared) {
			shared = indent
		}
	}
	for i, line := range lines {
		lines[i] = strings.TrimRight(line[min(max(shared, 0), len(line)):], " ")
	}
	return strings.Join(lines, "\n")
}
