package clidocs

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestSitePageKeepsHelpTextReadableAsMDX(t *testing.T) {
	root := &cobra.Command{Use: "tool", Long: "The tool.", Run: func(*cobra.Command, []string) {}}
	sub := &cobra.Command{
		Use: "send <file> [flags]", Short: "Send a file", Example: "  tool send a.txt",
		Long: "Sends <file> to {host}; --to names it, see `tool ls`.\n\n  0  sent\n  1  failed\n\n- first\n  continued",
		Run:  func(*cobra.Command, []string) {},
	}
	sub.Flags().String("to", "TOOL_HOST", "the `machine` to send to")
	sub.AddCommand(&cobra.Command{Use: "list", Short: "List", Run: func(*cobra.Command, []string) {}})
	root.AddCommand(sub)
	files, _ := Generate(root, "Tool")
	page := string(files[siteDir+"tool/send.mdx"])
	for _, want := range []string{
		"title: \"tool send\"", "Sends &lt;file&gt; to &#123;host&#125;; `--to` names it, see `tool ls`.",
		"```text\n0  sent\n1  failed\n```", "- first\n  continued", "```sh\ntool send a.txt\n```",
		"- `--to <machine>`: the machine to send to (default `TOOL_HOST`)\n", "\n## tool send list\n",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q:\n%s", want, page)
		}
	}
	if strings.Contains(page, "Global options") || strings.Contains(page, "--help`") {
		t.Errorf("the page carries man page text:\n%s", page)
	}
	if overview := string(files[siteDir+"tool.mdx"]); !strings.Contains(overview, "| [`tool send`](/reference/tool/send) | Send a file |") {
		t.Errorf("the overview lacks the command:\n%s", overview)
	}
}
