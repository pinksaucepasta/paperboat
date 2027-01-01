#!/bin/sh
# Fails when a dependency of the module has a licence the project may not ship.
# usage: tools/checks/verify-licenses.sh <module>   (cli or server)
set -eu
. "$(dirname -- "$0")/verify-lib.sh"
module_setup "$@"
guard_go_files "license analysis"

cd "$root"
case $module in
cli)
	own_module=$(GOTOOLCHAIN=local go list -f '{{.Module.Path}}' ./cmd/pb)
	test -n "$own_module" || { echo "cannot resolve the CLI's own module" >&2; exit 1; }
	# go-licenses still traverses dependencies of ignored packages. The trailing
	# slash excludes our repository's packages, not similarly named external repos.
	set -- "--ignore=$own_module/" ./cmd/pb ./cmd/pb-tray
	;;
server) set -- --ignore=github.com/pinksaucepasta/paperboat ./ee/cmd/paperboat-server ;;
*) echo "license analysis: no entry point defined for $module" >&2; exit 64 ;;
esac

# Licences the classifier does not know, reviewed by hand: one list for both modules, since go.work picks one version.
exceptions="$root/../cli"
GOTOOLCHAIN=local go list -m -json all > "$snapshot/modules.json"
python3 "$exceptions/tools/verify-license-exceptions.py" \
	"$exceptions/upstream/license-exceptions.json" "$snapshot/modules.json" > "$snapshot/ignored"
while IFS= read -r ignored_module; do
	set -- "--ignore=$ignored_module" "$@"
done < "$snapshot/ignored"
GOTOOLCHAIN=local go run github.com/google/go-licenses@v1.6.0 check --disallowed_types=forbidden,restricted,unknown "$@"
