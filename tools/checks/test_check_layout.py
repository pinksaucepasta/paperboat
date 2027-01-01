"""check_layout.py on a made-up tree: what belongs passes, what does not is named."""
import unittest

import check_layout

GOOD = ["renovate.json", "Makefile", ".dockerignore", "cli/cmd/pb/main.go", "cli/appcore/a.go", "cli/sqlc.yaml", "server/ee/x.go",
        "helper/go.mod", "relay/README.md", "console/next.config.ts", "console/tools/check.mjs", "status/lib/worker.ts",
        "packages/ui/lib/a.ts", "shared/policy/README.md"]


class LayoutTest(unittest.TestCase):
    def test_the_layout_passes(self):
        self.assertEqual(check_layout.problems(GOOD), [])

    def test_strays_are_named(self):
        bad = ["relay/selfhost/a.go", "edge/sqlc.yaml", "marketing/og.mjs", "status/deploy.sh", "cli/Makefile", "docs/README",
               "helper/renovate.json", "server/.dockerignore"]
        found = {line.split(":")[0] for line in check_layout.problems(GOOD + bad)}
        self.assertEqual(found, {"relay/selfhost", "edge/sqlc.yaml", "marketing/og.mjs", "status/deploy.sh", "cli/Makefile",
                                 "docs/README", "helper/renovate.json", "server/.dockerignore"})

    def test_the_root_files_are_required(self):
        self.assertEqual(len(check_layout.problems(GOOD[3:])), 3)


if __name__ == "__main__":
    unittest.main()
