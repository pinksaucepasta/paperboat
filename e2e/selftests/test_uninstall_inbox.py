"""The Inbox rule of pb uninstall: the real listing script on real folders, and the judgement over what it lists."""
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

from e2e.core import verdict as V
from e2e.fixtures import uninstall_inbox as I


class Folders(unittest.TestCase):
    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.home = Path(os.path.realpath(folder.name))
        self.root = f'{self.home}/Paperboat'

    def make(self, name, text=None):
        path = self.home / 'Paperboat' / name
        (path if text is None else path.parent).mkdir(parents=True, exist_ok=True)
        if text is not None:
            path.write_text(text)
        return path

    def read(self, *shells):
        script = I.POSIX_READ.format(homes=f'"{self.home}"')
        done = subprocess.run([*(shells or ('sh',)), '-c', script], capture_output=True, text=True, timeout=60)
        self.assertEqual(done.returncode, 0, done.stderr)
        return I.parse(done.stdout)

    def test_no_folder_is_an_empty_snapshot(self):
        self.assertEqual(self.read(), {})

    def test_names_sizes_and_content_are_read(self):
        self.make('Inbox/a folder/two words.txt', 'hello\n')
        entries = self.read()[self.root]
        self.assertEqual(sorted(entries), ['', 'Inbox', 'Inbox/a folder', 'Inbox/a folder/two words.txt'])
        kind, size, sha = entries['Inbox/a folder/two words.txt']
        self.assertEqual((kind, size), ('file', 6))
        self.assertEqual(sha, '5891b5b522d5df086d0ff0b110fbd9d21bb4fc7163af34d08286a2e846f6be03')

    def test_a_link_is_a_link_and_is_not_followed(self):
        (self.home / 'elsewhere' / 'Inbox').mkdir(parents=True)
        (self.home / 'Paperboat').symlink_to(self.home / 'elsewhere')
        self.assertEqual(self.read()[self.root], {'': ('link', 0, '-')})

    @unittest.skipIf(os.geteuid() == 0, 'root reads everything')
    def test_a_folder_that_cannot_be_listed_is_an_error_not_an_empty_one(self):
        locked = self.make('Inbox/locked')
        locked.chmod(0)
        self.addCleanup(locked.chmod, 0o755)
        done = subprocess.run(['sh', '-c', I.POSIX_READ.format(homes=f'"{self.home}"')], capture_output=True,
                              text=True, timeout=60)
        self.assertNotEqual(done.returncode, 0)

    # ---- both directions of the rule, on what the script really lists
    def judged(self, uninstall, said=()):
        before = self.read()
        uninstall()
        return I.judge(before, self.read(), said)

    def test_an_empty_inbox_has_to_go_with_its_folder(self):
        for made in (['Inbox'], ['']):
            with self.subTest(made):
                self.setUp()
                self.make(made[0])
                wrong, unclear = self.judged(lambda: None)
                self.assertIn('left behind although the Inbox held no user file', wrong[0])
                self.assertEqual(unclear, [])

    def test_gone_is_right(self):
        inbox = self.make('Inbox')
        self.assertEqual(self.judged(lambda: (inbox.rmdir(), inbox.parent.rmdir())), ([], []))

    def test_only_the_inbox_removed_and_the_folder_left_is_wrong(self):
        inbox = self.make('Inbox')
        wrong, _ = self.judged(inbox.rmdir)
        self.assertEqual(wrong, [f"left behind although the Inbox held no user file: ['{self.root}']"])

    def test_a_kept_file_has_to_be_unchanged_and_said(self):
        self.make('Inbox/received.txt', 'x')
        said = [f'{self.root}/Inbox']
        self.assertEqual(self.judged(lambda: None, said), ([], []))
        wrong, _ = self.judged(lambda: None)
        self.assertIn('did not say it kept it', wrong[0])
        wrong, _ = self.judged(lambda: self.make('Inbox/received.txt', 'y'), said)
        self.assertIn('changed in pb uninstall', wrong[0])
        wrong, _ = self.judged((self.home / 'Paperboat' / 'Inbox' / 'received.txt').unlink, said)
        self.assertIn('is gone after pb uninstall', wrong[0])

    def test_anything_beside_the_inbox_is_left_over_even_when_files_are_kept(self):
        self.make('Inbox/received.txt', 'x')
        self.make('state.json', '{}')
        wrong, _ = self.judged(lambda: None, [f'{self.root}/Inbox'])
        self.assertEqual(wrong, [f"left in {self.root} beside the Inbox: ['state.json']"])

    def test_saying_kept_when_nothing_was_there_is_wrong(self):
        wrong, _ = I.judge({}, {}, {f'{self.root}/Inbox'})
        self.assertIn('where the harness found no Inbox', wrong[0])
        inbox = self.make('Inbox')
        wrong, _ = self.judged(lambda: (inbox.rmdir(), inbox.parent.rmdir()), [f'{self.root}/Inbox'])
        self.assertIn('which held no user file', wrong[0])

    def test_hidden_system_files_and_empty_folders_are_not_judged(self):
        cases = (('Inbox/.DS_Store', 'x'), ('Inbox/desktop.ini', 'x'), ('Inbox/Thumbs.db', 'x'),
                 ('Inbox/.partial/file', 'x'), ('Inbox/empty', None))
        for name, text in cases:
            with self.subTest(name):
                self.setUp()
                self.make(name, text)
                wrong, unclear = self.judged(lambda: None)
                self.assertEqual(wrong, [])
                self.assertIn(name.split('/')[1], unclear[0])


class Said(unittest.TestCase):
    def test_the_sentence_and_the_json_field(self):
        sentence = ('Kept your Paperboat Inbox at /Users/a b/Paperboat/Inbox: it holds files you received. Delete it '
                    'yourself when you no longer need them.\r\n')
        self.assertEqual(I.said_kept([sentence]), {'/Users/a b/Paperboat/Inbox'})
        self.assertEqual(I.said_kept(['{"inbox_kept":["C:\\\\Users\\\\a\\\\Paperboat\\\\Inbox"]}']),
                         {'C:\\Users\\a\\Paperboat\\Inbox'})
        self.assertEqual(I.said_kept(['{"inbox_kept": "/home/a/Paperboat/Inbox"}', '', None]),
                         {'/home/a/Paperboat/Inbox'})
        self.assertEqual(I.said_kept(['{"inbox_preserved":true}', 'The Paperboat Inbox is kept if it holds files']),
                         set())

    def test_a_windows_listing_is_read_and_its_path_matched_whatever_the_case(self):
        listed = ('R\tC:\\Users\\a\\Paperboat\r\ndir\t0\t-\tC:\\Users\\a\\Paperboat\r\n'
                  'dir\t0\t-\tC:\\Users\\a\\Paperboat\\Inbox\r\n'
                  'file\t3\tabc\tC:\\Users\\a\\Paperboat\\Inbox\\f.txt\r\nPBE2E-INBOX-READ\r\n')
        snapshot = I.parse(listed)
        self.assertEqual(sorted(snapshot['C:\\Users\\a\\Paperboat']), ['', 'Inbox', 'Inbox/f.txt'])
        self.assertEqual(I.judge(snapshot, snapshot, {'c:\\users\\A\\Paperboat\\Inbox'}), ([], []))

    def test_anything_else_in_a_listing_is_an_error(self):
        for output in ('', 'R\t/h/Paperboat\n', 'Access denied\nPBE2E-INBOX-READ\n'):
            with self.subTest(output), self.assertRaises(V.SetupError):
                I.parse(output)


if __name__ == '__main__':
    unittest.main()
