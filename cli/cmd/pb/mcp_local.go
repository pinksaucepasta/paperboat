package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/shared/mcpcatalog"
)

// The tools that need this computer: they reach machines over Paperboat's private network, or use its files and ENV.

type mcpFileInput struct {
	mcpcatalog.Workspace
	Machine string `json:"machine" jsonschema:"machine name or ID"`
	Path    string `json:"path" jsonschema:"file on the machine: absolute, or ~/ for the home folder"`
}

type mcpReadInput struct {
	mcpFileInput
	Offset int64 `json:"offset,omitempty" jsonschema:"start at this byte: next_offset of the last answer"`
}

type mcpWriteInput struct {
	mcpFileInput
	Content string `json:"content"`
	Append  bool   `json:"append,omitempty" jsonschema:"add to the end instead of replacing the file"`
}

type mcpEditInput struct {
	mcpFileInput
	Old string `json:"old" jsonschema:"exact text to replace; it must be in the file once unless all is true"`
	New string `json:"new"`
	All bool   `json:"all,omitempty" jsonschema:"replace every occurrence"`
}

type mcpShareInput struct {
	mcpcatalog.Workspace
	Target    string `json:"target" jsonschema:"what runs on this computer: a port (3000) or a URL"`
	Access    string `json:"access,omitempty" jsonschema:"who can open it: private is only the person (default)"`
	ExpiresIn string `json:"expires_in,omitempty" jsonschema:"end it after this long, up to 24h; default until it is stopped"`
}

func (s *mcpServer) localTools() []mcpcatalog.Tool {
	const change, destroy = mcpcatalog.Change, mcpcatalog.Destroy
	return []mcpcatalog.Tool{
		mcpcatalog.New(mcpcatalog.Tool{Name: "exec", Title: "Run a command", Toolset: "exec", Kind: destroy, OpenWorld: true, Timeout: 90 * time.Second,
			Description: "Run a shell command on one or many machines. A command that takes longer than wait_seconds keeps running and answers with a run ID for exec_continue."},
			nil, nil, s.exec),
		mcpcatalog.New(mcpcatalog.Tool{Name: "exec_continue", Title: "Continue a command", Toolset: "exec", Kind: destroy, OpenWorld: true, Timeout: 90 * time.Second,
			Description: "Read more output of a running command, wait for it to end, send it input or stop it."}, nil, nil, s.execContinue),
		mcpcatalog.New(mcpcatalog.Tool{Name: "file_read", Title: "Read a file", Toolset: "files", OpenWorld: true, Timeout: 2 * time.Minute,
			Description: "Read a text file on a machine, or list a folder. Long files come in parts. Values that look like secrets are shown as [REDACTED]."}, nil, nil, s.readFile),
		mcpcatalog.New(mcpcatalog.Tool{Name: "file_write", Title: "Write a file", Toolset: "files", Kind: destroy, OpenWorld: true, Timeout: 2 * time.Minute,
			Description: "Create, replace or append to a text file on a machine. To change part of a file use file_edit, which keeps what file_read hides."}, nil, nil, s.writeFile),
		mcpcatalog.New(mcpcatalog.Tool{Name: "file_edit", Title: "Edit a file", Toolset: "files", Kind: destroy, OpenWorld: true, Timeout: 2 * time.Minute,
			Description: "Replace exact text in a file on a machine and leave the rest as it is."}, nil, nil, s.editFile),
		mcpcatalog.New(mcpcatalog.Tool{Name: "file_send", Title: "Send files", Toolset: "files", Kind: change, OpenWorld: true, Timeout: 30 * time.Minute,
			Description: "Send files or folders from this computer to a machine's Paperboat Inbox."}, nil, nil,
			func(ctx context.Context, caller *mcpcatalog.Caller, in struct {
				mcpcatalog.Workspace
				Paths   []string `json:"paths" jsonschema:"absolute paths on this computer"`
				Machine string   `json:"machine" jsonschema:"machine name or ID"`
			}) (any, error) {
				if len(in.Paths) == 0 {
					return nil, errors.New("name at least one file")
				}
				for _, path := range in.Paths {
					if !filepath.IsAbs(path) {
						return nil, fmt.Errorf("%q is not an absolute path", path)
					}
				}
				machine, err := caller.Machine(ctx, in.Machine)
				if err != nil {
					return nil, err
				}
				return s.pbJSON(ctx, caller.Workspace, append([]string{"send", "--json", fmt.Sprintf("--to=%v", machine["id"]), "--"}, in.Paths...)...)
			}),
		mcpcatalog.New(mcpcatalog.Tool{Name: "tunnel_share", Title: "Share a local app", Toolset: "tunnels", Kind: change, OpenWorld: true, Timeout: 2 * time.Minute,
			Description: "Give something running on this computer a temporary tunnel: it ends when it is stopped or its time is up. Private by default; team or public needs the person's approval."},
			map[string][]string{"access": {"private", "team", "public"}},
			func(in mcpShareInput, _ mcpcatalog.Names) string {
				switch in.Access {
				case "team":
					return "Let teammates with access open " + strconv.Quote(in.Target) + " on this computer."
				case "public":
					return "Let anyone with the link open " + strconv.Quote(in.Target) + " on this computer."
				}
				return ""
			},
			func(ctx context.Context, caller *mcpcatalog.Caller, in mcpShareInput) (any, error) {
				if in.Access == "" {
					in.Access = "private"
				}
				args := []string{"preview", "--background", "--json", "--" + in.Access}
				if in.ExpiresIn != "" {
					args = append(args, "--ttl="+in.ExpiresIn)
				}
				answer, err := s.pbJSON(ctx, caller.Workspace, append(args, "--", in.Target)...)
				if lease, ok := answer.(map[string]any); ok {
					return mcpSubset(lease, "id", "name", "stable_endpoint", "summary_code", "access_mode", "effective_access", "expires_at", "target"), err
				}
				return answer, err
			}),
		mcpcatalog.New(mcpcatalog.Tool{Name: "exit_node_use", Title: "Use an exit node", Toolset: "network", Kind: change, Idempotent: true, OpenWorld: true,
			Description: "Send this computer's browser traffic through a machine, or stop doing so. Needs the person's approval to start."}, nil,
			func(in mcpExitInput, names mcpcatalog.Names) string {
				if in.Machine == "" {
					return ""
				}
				return "Send this computer's browser traffic to the internet through " + names.Machine(in.Machine) + "."
			},
			func(ctx context.Context, caller *mcpcatalog.Caller, in mcpExitInput) (any, error) {
				if in.Machine == "" {
					return s.pbJSON(ctx, caller.Workspace, "exit", "off", "--json")
				}
				machine, err := caller.Machine(ctx, in.Machine)
				if err != nil {
					return nil, err
				}
				return s.pbJSON(ctx, caller.Workspace, "exit", "use", "--json", "--", fmt.Sprint(machine["id"]))
			}),
		mcpcatalog.New(mcpcatalog.Tool{Name: "diagnose", Title: "Find what is wrong", Toolset: "machines", Timeout: 2 * time.Minute,
			Description: "Check Paperboat on this computer, and the connection to a machine if you name one. It only looks and says what to do."}, nil, nil,
			func(ctx context.Context, caller *mcpcatalog.Caller, in struct {
				mcpcatalog.Workspace
				Machine string `json:"machine,omitempty" jsonschema:"machine name or ID"`
			}) (any, error) {
				args := []string{"doctor", "--json"}
				if in.Machine != "" {
					machine, err := caller.Machine(ctx, in.Machine)
					if err != nil {
						return nil, err
					}
					args = append(args, "--", fmt.Sprint(machine["id"]))
				}
				return s.pbJSON(ctx, caller.Workspace, args...)
			}),
		mcpcatalog.New(mcpcatalog.Tool{Name: "env_names", Title: "List ENV names", Toolset: "env",
			Description: "List the names of the ENV variables commands on this computer can get, never their values. `pb env run -- <command>` gives them to a program without showing them."}, nil, nil,
			func(ctx context.Context, caller *mcpcatalog.Caller, _ mcpcatalog.Workspace) (any, error) {
				return s.pbJSON(ctx, caller.Workspace, "env", "names", "--json")
			}),
	}
}

type mcpExitInput struct {
	Machine string `json:"machine,omitempty" jsonschema:"machine name or ID offered as an exit node; leave out to stop using one"`
}

const (
	// mcpReadBytes is one part of a file.
	mcpReadBytes = 24 << 10
	// mcpEditBytes bounds a file file_edit changes.
	mcpEditBytes = 900 << 10
)

// The file scripts take the path as an argument (or as base64 on Windows), so no name can become a command.
const (
	mcpExpandHome = `p=$1; case $p in "~/"*) p=$HOME/${p#"~/"};; "~") p=$HOME;; esac; `
	mcpReadScript = mcpExpandHome + `if [ -d "$p" ]; then echo folder; LC_ALL=C ls -lA -- "$p"; else s=$(wc -c <"$p") || exit 1; echo $s; tail -c +"$2" <"$p" | head -c "$3"; fi`
	// The new content is complete on the machine before the file changes, and the file keeps its owner, mode and links.
	mcpWriteScript = mcpExpandHome + `t=$(mktemp) || exit 1; trap 'rm -f "$t"' EXIT; cat >"$t"; [ "$(wc -c <"$t" | tr -d ' ')" = "$2" ] || { echo "the content did not arrive whole; nothing was changed" >&2; exit 1; }; if [ "$3" = append ]; then cat "$t" >>"$p"; else cat "$t" >"$p"; fi`
)

func mcpPowerShell(path string, script string) []string {
	quoted := base64.StdEncoding.EncodeToString([]byte(path))
	full := `$ErrorActionPreference='Stop'; try { $p=[Text.Encoding]::UTF8.GetString([Convert]::FromBase64String('` + quoted + `')); if ($p -eq '~' -or $p.StartsWith('~/') -or $p.StartsWith('~\')) { $p=$HOME+$p.Substring(1) }; ` + script + ` } catch { [Console]::Error.WriteLine($_.Exception.Message); exit 1 }`
	var wide []byte
	for _, unit := range utf16.Encode([]rune(full)) {
		wide = binary.LittleEndian.AppendUint16(wide, unit)
	}
	return []string{"powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-EncodedCommand", base64.StdEncoding.EncodeToString(wide)}
}

// mcpFile finds the machine of a file call and checks the path.
func mcpFile(ctx context.Context, caller *mcpcatalog.Caller, in mcpFileInput) (map[string]any, error) {
	if in.Path == "" || strings.ContainsAny(in.Path, "\x00\r\n") {
		return nil, errors.New("the path is not valid")
	}
	machine, err := caller.Machine(ctx, in.Machine)
	if err != nil {
		return nil, err
	}
	absolute := strings.HasPrefix(in.Path, "/") || in.Path == "~" || strings.HasPrefix(in.Path, "~/")
	if mcpWindows(machine) {
		absolute = len(in.Path) > 2 && in.Path[1] == ':' && (in.Path[2] == '\\' || in.Path[2] == '/') || strings.HasPrefix(in.Path, `\\`) || strings.HasPrefix(in.Path, "~")
	}
	if !absolute {
		return nil, errors.New("the path must be absolute, or start with ~/")
	}
	return machine, nil
}

// readBytes returns size (or "folder") and up to limit bytes of a file from offset.
func (s *mcpServer) readBytes(ctx context.Context, workspace string, machine map[string]any, path string, offset int64, limit int) (string, []byte, error) {
	argv := []string{"sh", "-c", mcpReadScript, "sh", path, strconv.FormatInt(offset+1, 10), strconv.Itoa(limit)}
	if mcpWindows(machine) {
		argv = mcpPowerShell(path, fmt.Sprintf(`$o=[Console]::OpenStandardOutput(); function say([byte[]]$b,[int]$n) { $o.Write($b,0,$n) }; if (Test-Path -LiteralPath $p -PathType Container) { $t="folder`+"`n"+`"+((Get-ChildItem -Force -LiteralPath $p | ForEach-Object { "{0} {1,12} {2:u} {3}" -f $_.Mode,$_.Length,$_.LastWriteTimeUtc,$_.Name }) -join "`+"`n"+`"); $b=[Text.Encoding]::UTF8.GetBytes($t); say $b $b.Length } else { $f=[IO.File]::Open($p,'Open','Read','ReadWrite'); try { $h=[Text.Encoding]::ASCII.GetBytes("$($f.Length)`+"`n"+`"); say $h $h.Length; [void]$f.Seek(%d,'Begin'); $b=New-Object byte[] %d; $n=0; while ($n -lt $b.Length) { $r=$f.Read($b,$n,$b.Length-$n); if ($r -le 0) { break }; $n+=$r }; say $b $n } finally { $f.Close() } }; $o.Flush()`, offset, limit))
	}
	out, err := s.remote(ctx, workspace, machine, argv, nil)
	if err != nil {
		return "", nil, err
	}
	head, body, found := bytes.Cut(out, []byte("\n"))
	if !found {
		return "", nil, errors.New("the machine's answer could not be read")
	}
	return strings.TrimSpace(string(head)), body, nil
}

func (s *mcpServer) readFile(ctx context.Context, caller *mcpcatalog.Caller, in mcpReadInput) (any, error) {
	if in.Offset < 0 {
		return nil, errors.New("offset must not be negative")
	}
	machine, err := mcpFile(ctx, caller, in.mcpFileInput)
	if err != nil {
		return nil, err
	}
	head, body, err := s.readBytes(ctx, caller.Workspace, machine, in.Path, in.Offset, mcpReadBytes)
	if err != nil {
		return nil, err
	}
	if head == "folder" {
		listing := string(body)
		if len(listing) > mcpReadBytes {
			listing = listing[:mcpReadBytes] + "\n[cut: the folder holds more; list part of it with exec]"
		}
		return map[string]any{"folder": listing}, nil
	}
	size, err := strconv.ParseInt(head, 10, 64)
	if err != nil {
		return nil, errors.New("the machine's answer could not be read")
	}
	out := map[string]any{"size": size}
	end := in.Offset + int64(len(body))
	if end < size { // leave a character that was cut in half for the next part
		for cut := 0; cut < utf8.UTFMax && len(body) > 0; cut++ {
			if r, _ := utf8.DecodeLastRune(body); r != utf8.RuneError {
				break
			}
			body = body[:len(body)-1]
		}
		end = in.Offset + int64(len(body))
		out["next_offset"] = end
	}
	if !utf8.Valid(body) || bytes.IndexByte(body, 0) >= 0 {
		return map[string]any{"size": size, "binary": true, "note": "this is not a text file"}, nil
	}
	out["content"] = string(body)
	return out, nil
}

func (s *mcpServer) writeBytes(ctx context.Context, workspace string, machine map[string]any, path string, content []byte, add bool) error {
	mode := "replace"
	if add {
		mode = "append"
	}
	argv := []string{"sh", "-c", mcpWriteScript, "sh", path, strconv.Itoa(len(content)), mode}
	if mcpWindows(machine) {
		how := "Create"
		if add {
			how = "Append"
		}
		argv = mcpPowerShell(path, fmt.Sprintf(`$i=[Console]::OpenStandardInput(); $m=New-Object IO.MemoryStream; $i.CopyTo($m); if ($m.Length -ne %d) { throw 'the content did not arrive whole; nothing was changed' }; $f=[IO.File]::Open($p,'%s','Write'); try { $m.WriteTo($f) } finally { $f.Close() }`, len(content), how))
	}
	_, err := s.remote(ctx, workspace, machine, argv, bytes.NewReader(content))
	return err
}

func (s *mcpServer) writeFile(ctx context.Context, caller *mcpcatalog.Caller, in mcpWriteInput) (any, error) {
	machine, err := mcpFile(ctx, caller, in.mcpFileInput)
	if err != nil {
		return nil, err
	}
	if strings.Contains(in.Content, "[REDACTED]") {
		return nil, errors.New("the content holds [REDACTED], which stands for a secret file_read did not show: writing it would destroy the secret. Use file_edit to change only the parts you mean")
	}
	if err := s.writeBytes(ctx, caller.Workspace, machine, in.Path, []byte(in.Content), in.Append); err != nil {
		return nil, err
	}
	return map[string]any{"path": in.Path, "written_bytes": len(in.Content)}, nil
}

func (s *mcpServer) editFile(ctx context.Context, caller *mcpcatalog.Caller, in mcpEditInput) (any, error) {
	machine, err := mcpFile(ctx, caller, in.mcpFileInput)
	if err != nil {
		return nil, err
	}
	if in.Old == "" || in.Old == in.New || strings.Contains(in.New, "[REDACTED]") {
		return nil, errors.New("old must hold the text to replace, and new something else, without [REDACTED]")
	}
	head, body, err := s.readBytes(ctx, caller.Workspace, machine, in.Path, 0, mcpEditBytes)
	if err != nil {
		return nil, err
	}
	if head == "folder" {
		return nil, errors.New("this is a folder")
	}
	if head != strconv.Itoa(len(body)) {
		return nil, fmt.Errorf("the file is larger than %d bytes; change it with exec", mcpEditBytes)
	}
	count := bytes.Count(body, []byte(in.Old))
	switch {
	case count == 0:
		return nil, errors.New("the file does not hold that text exactly; read it again")
	case count > 1 && !in.All:
		return nil, fmt.Errorf("the file holds that text %d times; give more of the text around it, or set all", count)
	}
	changed := bytes.ReplaceAll(body, []byte(in.Old), []byte(in.New))
	if err := s.writeBytes(ctx, caller.Workspace, machine, in.Path, changed, false); err != nil {
		return nil, err
	}
	return map[string]any{"path": in.Path, "replaced": count}, nil
}
