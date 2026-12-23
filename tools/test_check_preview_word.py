"""Contract of the check that a link is called a tunnel, not a preview."""
import unittest

import check_preview_word


class PreviewWordTest(unittest.TestCase):
    def test_reports_every_use_for_a_link(self):
        found = check_preview_word.violations({
            "server/a.go": 'mux.Handle("POST /v1/previews", h)\nx := 1\n// pb preview makes a preview lease\n',
            "console/b.tsx": "<Link href={`/previews/${id}`}>",
            "shared/previewdispatch/c.go": "package dispatch",
            "server/internal/billing/workspace.go": "// a new public preview",
            "server/internal/accountdeletion/preview.go": 'Previews int `json:"previews"`',
        })
        self.assertEqual([(path, number) for path, number, _ in found], [
            ("console/b.tsx", 1), ("server/a.go", 1), ("server/a.go", 3), ("server/internal/accountdeletion/preview.go", 1),
            ("server/internal/billing/workspace.go", 1), ("shared/previewdispatch/c.go", 0)])

    def test_the_command_and_a_look_ahead_keep_the_word(self):
        self.assertEqual(check_preview_word.violations({
            "README.md": "pb preview 3000\npb preview stop web",
            "cli/docs/cli/pb_preview_stop.md": "## pb preview stop",
            "server/x.go": '"GET /v1/billing/workspaces/teams/{team_id}/seats/preview"\n"/v1/account/deletion-preview"\n"/v1/admin/breakglass/preview"',
            "server/internal/billing/stripe_seats.go": "func PreviewSeats() SeatPreview",
            "cli/internal/windowsopenssh/compatibility.json": '"package_id": "Microsoft.OpenSSH.Preview"',
            "server/internal/db/migrations/001_baseline.sql": "CREATE TABLE preview_leases",
        }), [])


if __name__ == "__main__":
    unittest.main()
