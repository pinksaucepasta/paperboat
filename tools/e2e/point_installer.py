"""point_installer.py INSTALL_SH OUT ALLOWED_SIGNERS: install.sh downloading the release at file:///release, signed by
the run's own key, as e2e/suites/golden/g33_real_user.py point_at does. Each line must be found exactly once, so a
changed installer fails here instead of reaching the real release."""
import re
import sys

source, target, signers = sys.argv[1:4]
script = open(source).read()
for pattern, replacement in [
    (r"(?m)^allowed_signers='paperboat-release .*'$", f"allowed_signers='{signers}'"),
    (re.escape('requested_version=${PB_VERSION:-latest}'), 'requested_version=${PB_VERSION:-2099.01.01.1}'),
    (re.escape('release_url="https://github.com/$repository/releases/download/$version"'), 'release_url="file:///release"'),
    (re.escape("""--proto '=https' --proto-redir '=https' "$1" -o "$4\""""),
     """--proto '=file' --proto-redir '=file' "$1" -o "$4\""""),
]:
    script, found = re.subn(pattern, lambda _: replacement, script)
    if found != 1:
        sys.exit(f'install.sh: {pattern!r} found {found} times, want once')
open(target, 'w').write(script)
