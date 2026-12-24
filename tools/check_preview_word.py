#!/usr/bin/env python3
"""Fails when "preview" is used for a link: that is a tunnel (one that ends by itself is a temporary tunnel).

Usage: tools/check_preview_word.py          every use outside the lists below, as path:line: text
       tools/check_preview_word.py --left   only how many are left, by area

The word stays for the `pb preview` command and for a look at something before it happens. ALLOWED is the whole
inventory of those: a new one is added here with its reason, or it is a mention that should say tunnel.
"""
import collections
import re
import subprocess
import sys
from pathlib import Path

REPO = Path(__file__).resolve().parent.parent

WORD = re.compile("preview", re.I)

# Records of what was, and generated copies of names checked at their source.
SKIPPED = re.compile(r"""^(CHECKLIST|PLAN|WHITEBOARD)\.md$ | (^|/)CHANGELOG\.md$ | ^server/internal/db/(migrations/|\w*migrations?_test\.go$)
    | ^tools/(test_)?check_preview_word\.py$ | (^|/)(package-lock\.json|bun\.lock|go\.sum)$ | ^tools/skip-(allowlist|baseline)\.txt$
    # Another lane renames the marketing site.
    | ^marketing/""", re.X)

# (path, text, reason): in files whose path matches, a use inside a match of text is allowed.
ANY = ""
ALLOWED = [
    # The command.
    (ANY, r"\bpb([ -]|_)preview(?!s)([_-][a-z]+(-[a-z]+)*)?", "the `pb preview` command, its pages and its subcommands"),
    (r"^cli/docs/(cli/pb_preview|man/man1/pb-preview)", r"preview(?!s)", "the command's own reference pages"),
    # The `pb preview` command's own code, and the values that name the command.
    (r"^cli/(cmd/pb|internal/preferences)/", r"(?-i:\w+Preview\w*|preview[A-Z0-9]\w*)", "Go identifiers of the `pb preview` command"),
    (r"^cli/(cmd/pb|internal/preferences)/", r"(covr2setup_)?preview_[a-z_]+\.go", "the files that are the `pb preview` command"),
    (r"^cli/(cmd/pb|internal/preferences)/", r"[\"'`]preview(?=[\"'`]| (\d|--|%s|http|stop\b|status\b|<|\[))|\"preview tunnel (access|link)", "the command's name as an argument, a `port_action` value or a search word"),
    (ANY, r"port_action[\"']?( ?[:=] ?| must be )[\"']?preview( or tunnel)?", "the `port_action` preference names the commands"),
    (r"^cli/README\.md$", r"\"preview\": \{", "the `pb preview` command's defaults in the configuration file"),
    (r"^console/scripts/check-new-links\.mjs$", r"\\bpreviews\?\\b", "the check that the console never says the word"),
    (r"^console/components/github/github-connect\.tsx$", r"link preview", "a chat app's preview of a link"),
    (r"^console/lib/enrollment\.ts$|^server/internal/\w*machinealias/", r"(?<![\w-])preview(?![\w-])", "a machine cannot be named like the command"),
    (r"^(tools|e2e)/", r"(?<![\w-])preview(?=[\"']| +(\d|%|\{|\$|<|--|\\?[\"']|http|unix:|file:|list\b|stop\b|status\b|delete\b|inspect\b|replay\b|key\b|access\b|ip-rules\b|make-permanent\b))|(\bpb|\$\{?[Pp][Bb]\}?|\$\{?[PQ]\}?|pb\"|PB) +preview\b|\bg16_preview\b", "the command's name in a test or tool that runs it"),
    (ANY, r"(test_)?check_preview_word(\.py)?", "this check's own name"),
    (r"^tools/README\.md$", r"\"preview\" only for", "the row that describes this check"),
    (r"^shared/redact/errorwords\.txt$", r"\w*preview\w*", "words of the program's own error strings, written by tools/error-words.py"),
    # A look before it happens.
    (r"^cli/(README\.md|docs/|cmd/pb/preferences_command\.go)", r"`apply` previews|previews a bounded|the previewed file|\bpreview the (bounded )?support-bundle", "dry runs and the support bundle: a look before it happens"),
    (r"^cli/(cmd/pb/(tunnel_(doctor\w*|command|host_diagnostics)(_test)?|help_text_tunnel)\.go|internal/hostruntime/supportbundle/)", r"\w*preview\w*", "the support bundle shown before it is written"),
    (ANY, r"\w*(seat|deletion|break_?glass|notice|banner|announcement)s?[-_/ ]?preview\w*", "seat price, account deletion, break-glass, notice and banner previews"),
    (ANY, r"\bPreviewSeats\b|/v1/invoices/create_preview|\binvoice preview\b", "the price of a seat change, from Stripe's invoice preview"),
    (ANY, r"status[- ]?bar[-_ ]preview\w*|StatusBar\w*Preview\w*", "`pb config status-bar preview`"),
    (ANY, r"support[- ]bundle preview|previewed (bundle|revision|bytes)|preview of a bounded support bundle|ErrorInvalidPreview", "what a support bundle would hold"),
    (r"^server/internal/billing/(?!workspace\.go)|^server/internal/httpapi/workspace_seat_", r"preview", "the price of a seat change"),
    (r"^server/internal/breakglass/|^server/internal/httpapi/breakglass_|^admin/components/breakglass\.tsx$", r"preview", "what a break-glass run would do"),
    (r"^server/internal/customernotices/|^server/internal/httpapi/\w*notice|^admin/components/(notices|announcements?|announcement-preview)\.tsx$", r"preview", "a notice as its readers will get it"),
    (r"^server/internal/accountdeletion/|^server/internal/httpapi/account_deletion_|^console/(lib/account-deletion\.ts|components/delete-account\.tsx)$", r"preview(?!s|_)", "what deleting the account removes"),
    (r"^console/(lib/billing\.ts|components/billing/)", r"preview(?!s)", "the price of a seat change"),
    (r"^cli/internal/hostruntime/supportbundle/|^cli/cmd/pb/(tunnel_doctor|tunnel_host_diagnostics_test)\.go$", r"preview", "what a support bundle would hold"),
    (r"^cli/(cmd/pb/help_details\.go|docs/(cli/pb_config_|man/man1/pb-config-))", r"\bpreview (the|its|or|local)\b|, preview, or reset|\buse preview to\b", "look at a configuration before it is applied"),
    (r"^cli/(docs/(cli/README\.md|cli/pb_config_|man/man1/pb-config-)|README\.md$|cmd/pb/(statusbar_config|main_test_04_test)\.go$)", r"\bpreview\b(?=.*status bar)|status-bar preview|\bpreview\.(Flags|String)|\bvar preview\b|&preview\b|preview exited|preview width|\bpreview :=.*|\bpreview\.PreRunE|reset, preview\)|FailureFor\(\"preview\"|preview lines|\(preview\)", "`pb config status-bar preview`"),
    (r"^cli/docs/cli\.md$", r"A preview exits with status 2", "a change shown before it is run with its code"),
    (r"^cli/cmd/pb/(env_command_test|main_test_03_test)\.go$|^console/scripts/check-env-places\.mjs$", r"preview(?!s)", "a change shown before it is confirmed"),
    (r"^cli/cmd/pb/recipe_command_test\.go$|^console/components/environment/env-dialogs\.tsx$", r"(rotate|revoke) preview|data-import-preview", "a change shown before it is confirmed"),
    (r"^console/components/services/service-dialogs\.tsx$", r"\bpreview\b", "the name as it will read"),
    (r"^console/(NOTES\.md|components/announcement-banner\.tsx)$", r"proration preview|operator's preview", "seat price and banner previews"),
    (r"^server/docs/(runbooks/control-plane-credential-rotation|contracts/provider-contracts)\.md$", r"\bpreview refuses\b|\bbreakglass\b.*preview|local, preview, staging", "the break-glass preview; a deployment stage"),
    (r"^server/internal/transactionalmail/|^\.github/", r"PB_EMAIL_PREVIEW_DIR", "mails written to a folder to look at"),
    (r"^admin/scripts/check-admin\.mjs$", r"live preview|data-preview|the preview does not follow|previewed by the server|\"preview\"|preview write|dialog's preview|a good preview", "notice and banner previews"),
    # Look-aheads and names that exist elsewhere.
    (r"^(console|admin)/lib/api-schema\.d\.ts$|^server/docs/(openapi\.json|api\.md)$", r"Owner preview of purchased seat|Preview account deletion|Preview a break-glass run|The preview\.|\w*BreakGlass\w*Preview\w*|\"preview\"(?=,?$|: \{)|\bpreview(?=: components)|seats/preview|\bpreviews a$", "seat price, account deletion and break-glass previews"),
    (r"^server/internal/db/(unread\.sql|hot_path_plans_postgres_test\.go)$|^server/internal/retention/retention_postgres_test\.go$", r"\w*preview\w*", "database objects and columns kept until a later migration drops them"),
    (r"^server/internal/db/dbsqlc/models\.go$", r"\bPreview\b", "what a break-glass run said it would do"),
    (r"^server/internal/limits/README\.md$", r"preview_support\.go", "the file that is the `pb preview` command"),
    (r"^cli/docs/man/|status-bar_preview\.md$", r"pb(-config-status-bar)?-preview[\w-]*|help for preview", "generated reference pages of commands named preview"),
    (r"^cli/internal/errorreport/signals\.go$", r"\"preview\"", "the command's name as a reported operation"),
    (r"^cli/cmd/pb/preview_command_test\.go$", r"\"previews\"", "a command spelling that must not exist"),
    (r"^tools/device-smoke/(billing_console\.mjs|recipe_checks\.py|status_bar_lifecycle\.py|results/)", r"preview(?!s)", "a price or change shown before it happens, and `pb config status-bar preview`"),
    (r"^mobile/test/(app_icon_preview|screens_render_test)\.dart$", r"app_icon_preview(\.dart)?", "pictures of the app icon to look at"),
    # Other people's names and ordinary words.
    (r"^cli/internal/windowsopenssh/", r"OpenSSH( SSH Server |-)Preview", "Microsoft's OpenSSH package's firewall rules"),
    (ANY, r"Microsoft\.OpenSSH\.Preview|Win32-OpenSSH/\S*-Preview", "Microsoft's OpenSSH package"),
]
_ALLOWED = [(re.compile(path), re.compile(text, re.I)) for path, text, _ in ALLOWED]


def mentions(path: str, line: str) -> bool:
    """Whether line uses the word for a link."""
    spans = [m.span() for where, text in _ALLOWED if where.search(path) for m in text.finditer(line)]
    return any(not any(start <= use.start() and use.end() <= end for start, end in spans) for use in WORD.finditer(line))


def violations(files: dict[str, str]) -> list[tuple[str, int, str]]:
    found = []
    for path in sorted(files):
        if SKIPPED.search(path):
            continue
        if mentions(path, path):
            found.append((path, 0, "the file's name"))
        found += [(path, number, line.strip()[:160]) for number, line in enumerate(files[path].splitlines(), 1) if mentions(path, line)]
    return found


def tracked_files() -> dict[str, str]:
    names = subprocess.run(["git", "-C", str(REPO), "ls-files", "-z"], capture_output=True, check=True).stdout.decode().split("\0")
    files = {}
    for name in filter(None, names):
        path = REPO / name
        if path.is_file() and not path.is_symlink():
            data = path.read_bytes()
            files[name] = "" if b"\0" in data[:4096] else data.decode("utf-8", "replace")
    return files


def main() -> int:
    found = violations(tracked_files())
    if "--left" in sys.argv[1:]:
        lines, paths = collections.Counter(), collections.defaultdict(set)
        for path, _, _ in found:
            area = path.split("/")[0]
            lines[area] += 1
            paths[area].add(path)
        for area, count in lines.most_common():
            print(f"{area}: {count} lines in {len(paths[area])} files")
    else:
        print("\n".join(f"{path}:{number}: {text}" if number else f"{path}: {text}" for path, number, text in found))
    if found:
        print(f"{len(found)} uses of \"preview\" for a link: say tunnel (tools/check_preview_word.py lists what may keep the word)")
        return 1
    print("OK: preview is only the command and a look ahead")
    return 0


if __name__ == "__main__":
    sys.exit(main())
