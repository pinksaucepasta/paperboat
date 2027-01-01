import unittest

import nonadmin_install as check


# The product's own words (cli/internal/adminclient/adminclient.go Command/RequireAdmin): on Windows the refusal
# prints the executable's full path, never the literal words "pb install".
REAL = ('This needs an administrator. Run: '
        'C:\\Users\\runneradmin\\AppData\\Local\\Temp\\pbe2e.fcc5f129\\nonadmin\\pb.exe install --json '
        '(from a terminal opened with Run as administrator)')


class RefusalProblem(unittest.TestCase):
    def test_the_real_product_refusal_passes(self):
        self.assertEqual(check.refusal_problem(1, False, REAL), '')
        self.assertEqual(check.refusal_problem(1, None, REAL), '')
        self.assertEqual(check.refusal_problem(1, False,
                                               'This needs an administrator. Run: "C:\\pb.exe" install --json'), '')
        self.assertEqual(check.refusal_problem(1, False,
                                               'This needs an administrator. Run: sudo -- /usr/local/bin/pb install --json'), '')

    def test_anything_else_is_named(self):
        for rc, ok, message, why in (
                (0, False, REAL, 'not refused'),
                (1, True, REAL, 'not refused'),
                (1, False, 'This needs an administrator.', 'install command'),
                (1, False, 'Run: pb install --json', 'administrator'),
                (1, False, REAL.replace('administrator', 'elevated user'), 'administrator'),
                (1, False, 'Paperboat could not finish: installing the Paperboat service failed.', 'administrator')):
            with self.subTest(why=why, message=message[:40]):
                self.assertIn(why, check.refusal_problem(rc, ok, message))


if __name__ == '__main__':
    unittest.main()
