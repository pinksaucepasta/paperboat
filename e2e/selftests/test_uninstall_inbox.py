"""The Inbox rule of pb uninstall: the real listing script on real folders, and the judgement over what it lists."""
import base64
import os
from pathlib import Path
import shutil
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

    def read(self):
        done = subprocess.run(['sh', '-c', I.posix_read(f'"{self.home}"')], capture_output=True, text=True, timeout=60)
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

    def test_a_link_is_a_link_with_its_target_and_is_not_followed(self):
        outside = self.home / 'elsewhere'
        outside.mkdir()
        (outside / 'secret.txt').write_text('x')
        (self.make('Inbox') / 'shortcut').symlink_to(outside)
        entries = self.read()[self.root]
        self.assertEqual(sorted(entries), ['', 'Inbox', 'Inbox/shortcut'])
        self.assertEqual(entries['Inbox/shortcut'], ('link', 0, base64.b64encode(str(outside).encode()).decode()))

    def test_any_name_arrives_as_it_is(self):
        names = ['Inbox/Icon\r', 'Inbox/two\nlines', 'Inbox/tab\there', 'Inbox/caf\u00e9 [1] $HOME `x`']
        for name in names:
            self.make(name, 'x')
        self.assertEqual(sorted(self.read()[self.root]), sorted(['', 'Inbox', *names]))

    @unittest.skipIf(os.geteuid() == 0, 'root reads everything')
    def test_a_folder_that_cannot_be_listed_is_an_error_not_an_empty_one(self):
        locked = self.make('Inbox/locked')
        locked.chmod(0)
        self.addCleanup(locked.chmod, 0o755)
        done = subprocess.run(['sh', '-c', I.posix_read(f'"{self.home}"')], capture_output=True, text=True,
                              timeout=60)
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
                wrong = self.judged(lambda: None)
                self.assertIn('left behind although the Inbox held no user file', wrong[0])

    def test_gone_is_right(self):
        inbox = self.make('Inbox')
        self.assertEqual(self.judged(lambda: (inbox.rmdir(), inbox.parent.rmdir())), [])

    def test_only_the_inbox_removed_and_the_folder_left_is_wrong(self):
        inbox = self.make('Inbox')
        wrong = self.judged(inbox.rmdir)
        self.assertEqual(wrong, [f"left behind although the Inbox held no user file: ['{self.root}']"])

    def test_a_kept_file_has_to_be_unchanged_and_said(self):
        self.make('Inbox/received.txt', 'x')
        said = [f'{self.root}/Inbox']
        self.assertEqual(self.judged(lambda: None, said), [])
        wrong = self.judged(lambda: None)
        self.assertIn('did not say it kept it', wrong[0])
        wrong = self.judged(lambda: self.make('Inbox/received.txt', 'y'), said)
        self.assertIn('changed in pb uninstall', wrong[0])
        wrong = self.judged((self.home / 'Paperboat' / 'Inbox' / 'received.txt').unlink, said)
        self.assertIn('is gone after pb uninstall', wrong[0])

    def test_anything_beside_the_inbox_is_left_over_even_when_files_are_kept(self):
        self.make('Inbox/received.txt', 'x')
        self.make('state.json', '{}')
        wrong = self.judged(lambda: None, [f'{self.root}/Inbox'])
        self.assertEqual(wrong, [f"left in {self.root} beside the Inbox: ['state.json']"])

    def test_saying_kept_when_nothing_was_there_is_wrong(self):
        wrong = I.judge({}, {}, {f'{self.root}/Inbox'})
        self.assertIn('where the harness found no Inbox', wrong[0])
        inbox = self.make('Inbox')
        wrong = self.judged(lambda: (inbox.rmdir(), inbox.parent.rmdir()), [f'{self.root}/Inbox'])
        self.assertIn('which held no user file', wrong[0])

    # ---- Linux and Windows: the Inbox is ~/Downloads/Paperboat itself, and Downloads is the user's
    def test_the_inbox_in_downloads_goes_when_empty_and_stays_with_files(self):
        inbox = self.home / 'Downloads' / 'Paperboat'
        inbox.mkdir(parents=True)
        (inbox / '.paperboat-receipts.json').write_text('{}')
        self.assertIn('left behind although the Inbox held no user file', self.judged(lambda: None)[0])
        self.assertEqual(self.judged(lambda: shutil.rmtree(inbox)), [])
        (inbox / 'Inbox').mkdir(parents=True)
        (inbox / 'Inbox' / 'received.txt').write_text('x')
        self.assertEqual(I.user_files(self.read()), [f'{inbox}/Inbox/received.txt'])
        self.assertEqual(self.judged(lambda: None, [str(inbox)]), [])
        self.assertIn(f'{inbox} held 1 user file(s) and pb uninstall did not say it kept it', self.judged(lambda: None))
        self.assertIn('is gone after pb uninstall', self.judged(lambda: shutil.rmtree(inbox), [str(inbox)])[0])

    def test_the_windows_inbox_in_downloads(self):
        root = 'C:\\Users\\a\\Downloads\\Paperboat'
        kept = {root: {'': ('dir', 0, '-'), 'f.txt': ('file', 1, 'aa')}}
        self.assertEqual(I.judge(kept, kept, {'c:\\users\\A\\downloads\\paperboat'}), [])
        self.assertEqual(I.allow_user_data(I.judge(kept, kept, ()), kept),
                         ([], [f'ignored user data: {root}', f'ignored user data: {root}/f.txt']))

    # ---- each class of entry, in both directions
    def removed(self):
        shutil.rmtree(self.home / 'Paperboat')

    def assert_not_a_user_file(self, name, text='x'):
        """It has to go with the Inbox: left behind is wrong, gone is right, and nobody has to say anything."""
        self.make(name, text)
        self.assertEqual(I.user_files(self.read()), [], name)
        self.assertIn('left behind although the Inbox held no user file', self.judged(lambda: None)[0])
        self.assertEqual(self.judged(self.removed), [], name)

    def assert_a_user_file(self, make):
        """It has to stay as it was and be said: removed, or kept silently, is wrong."""
        make()
        said = [f'{self.root}/Inbox']
        self.assertEqual(len(I.user_files(self.read())), 1)
        self.assertEqual(self.judged(lambda: None, said), [])
        self.assertIn('did not say it kept it', self.judged(lambda: None)[0])
        self.assertIn('is gone after pb uninstall', self.judged(self.removed, said)[0])

    def test_empty_folders(self):
        for name in ('Inbox/empty', 'Inbox/a/b/c'):
            with self.subTest(name):
                self.setUp()
                self.assert_not_a_user_file(name, None)

    def test_operating_system_clutter(self):
        for name in ('.DS_Store', '._received.txt', '.localized', 'Icon\r', 'desktop.ini', 'Desktop.ini', 'Thumbs.db',
                     'a folder/.DS_Store'):
            with self.subTest(name):
                self.setUp()
                self.assert_not_a_user_file(f'Inbox/{name}')

    def test_paperboats_own_files_in_the_inbox_folder(self):
        for name in ('.paperboat-receipts.json', '.paperboat-receipts.lock',
                     '.paperboat-receipts.json.rejected-1764576000000000000',
                     '.paperboat-links.json', '.paperboat-links.lock', '.paperboat-senders.json', '.paperboat-ids.key', '..paperboat-ids.key557',
                     '.paperboat-delivery-0123456789abcdef', '.paperboat-transfer-transfer_0f8e2c1a-9b3d-4e5f-a617-28394a5b6c7d.part',
                     '.paperboat-transfer-self_0123456789abcdef.part',
                     '.paperboat-inbox-probe-2910551234',
                     # atomicfile's crash temporaries of the journal, Unix then Windows
                     '..paperboat-receipts.json5577006791947779410',
                     '.paperboat-0123456789abcdef0123456789abcdef'):
            with self.subTest(name):
                self.setUp()
                self.assert_not_a_user_file(f'Inbox/{name}')

    def test_every_other_file_is_the_users(self):
        for name in ('.env', '.hidden/file', 'Icon', 'ds_store', '.paperboat-notes', '.paperboat-receipts.json.bak',
                     '.paperboat-delivery-notes', '.paperboat-transfer-x', '.paperboat-inbox-probe-x',
                     # a marker's name anywhere but the Inbox folder itself is a name like any other
                     'a folder/.paperboat-receipts.json', 'zero bytes'):
            with self.subTest(name):
                self.setUp()
                self.assert_a_user_file(lambda: self.make(f'Inbox/{name}', '' if name == 'zero bytes' else 'x'))

    def test_a_name_that_only_starts_like_one_of_paperboats_is_the_users(self):
        digits = '0123456789abcdef' * 2
        for name in ('.paperboat', '.paperboat-', '.paperboat-my-backup', f'.paperboat-{digits[:31]}',
                     f'.paperboat-{digits}0', f'.paperboat-{digits.upper()}', f'.paperboat-{digits}.txt',
                     '..paperboat-receipts.json', '..paperboat-receipts.json123.bak', '..paperboat-receipts.jsonx1',
                     '.paperboat-receipts.json123', '..paperboat-receipts.json\u0661',
                     '.paperboat-receipts.lock.old', '.paperboat-transfer-x.part.txt', '.paperboat-transfer-x.part',
                     '.paperboat-transfer-tr_01ABC.part', '.paperboat-transfer-transfer_0F8E2C1A-9B3D-4E5F-A617-28394A5B6C7D.part',
                     '.paperboat-inbox-probe-123.txt', '.paperboat-delivery-0123456789abcdef.txt',
                     '.paperboat-receipts.json.rejected-1.txt', f'a folder/.paperboat-{digits}'):
            with self.subTest(name):
                self.setUp()
                self.assert_a_user_file(lambda: self.make(f'Inbox/{name}', 'x'))

    def test_a_link_is_the_users_whatever_its_name_and_has_to_stay_as_it_was(self):
        for name in ('shortcut', '.DS_Store', '.paperboat-receipts.lock'):
            with self.subTest(name):
                self.setUp()
                link = self.make('Inbox') / name
                self.assert_a_user_file(lambda: link.symlink_to('/nowhere/at all'))
        self.setUp()
        link = self.make('Inbox') / 'shortcut'
        link.symlink_to('/one')
        wrong = self.judged(lambda: (link.unlink(), link.symlink_to('/two')), [f'{self.root}/Inbox'])
        self.assertIn('changed in pb uninstall', wrong[0])

    def test_clutter_beside_a_kept_inbox_is_not_held_against_it(self):
        self.make('Inbox/received.txt', 'x')
        self.make('.DS_Store', 'x')
        self.assertEqual(self.judged(lambda: None, [f'{self.root}/Inbox']), [])


class Said(unittest.TestCase):
    def test_the_sentence_and_the_json_field(self):
        sentence = ('Kept your Paperboat Inbox at /Users/a b/Paperboat/Inbox: it holds files you received. Delete it '
                    'yourself when you no longer need them.\r\n')
        self.assertEqual(I.said_kept([sentence]), {'/Users/a b/Paperboat/Inbox'})
        self.assertEqual(I.said_kept(['{"inbox_kept":["C:\\\\Users\\\\a\\\\Paperboat\\\\Inbox"]}']),
                         {'C:\\Users\\a\\Paperboat\\Inbox'})
        self.assertEqual(I.said_kept(['{"inbox_kept": "/home/a/Downloads/Paperboat"}', '', None]),
                         {'/home/a/Downloads/Paperboat'})
        self.assertEqual(I.said_kept(['{"inbox_preserved":true}', 'The Paperboat Inbox is kept if it holds files']),
                         set())

    def test_a_windows_listing_is_read_and_its_path_matched_whatever_the_case(self):
        def b64(text):
            return base64.b64encode(text.encode()).decode()
        root = 'C:\\Users\\a\\Paperboat'
        listed = (f'R\t{b64(root)}\r\ndir\t0\t-\t{b64(root)}\r\ndir\t0\t-\t{b64(root + chr(92) + "Inbox")}\r\n'
                  f'file\t3\tabc\t{b64(root + chr(92) + "Inbox" + chr(92) + "f.txt")}\r\nPBE2E-INBOX-READ\r\n')
        snapshot = I.parse(listed)
        self.assertEqual(sorted(snapshot[root]), ['', 'Inbox', 'Inbox/f.txt'])
        self.assertEqual(I.judge(snapshot, snapshot, {'c:\\users\\A\\Paperboat\\Inbox'}), [])

    def test_on_windows_the_inbox_is_user_data_kept_or_not_and_stays_visible(self):
        root = 'C:\\Users\\a\\Paperboat'
        empty = {root: {'': ('dir', 0, '-'), 'Inbox': ('dir', 0, '-')}}
        wrong = I.judge({}, empty, set())  # an empty Inbox left behind: a failure everywhere else
        self.assertTrue(wrong)
        self.assertEqual(I.allow_user_data(wrong, empty), ([], [f'ignored user data: {root}/Inbox']))
        full = {root: {'': ('dir', 0, '-'), 'Inbox': ('dir', 0, '-'), 'Inbox/f.txt': ('file', 3, 'abc')}}
        wrong = I.judge(full, full, set())  # files kept but not said
        self.assertTrue(wrong)
        self.assertEqual(I.allow_user_data(wrong, full)[1], [f'ignored user data: {root}/Inbox', f'ignored user data: {root}/Inbox/f.txt'])
        self.assertEqual(I.allow_user_data(wrong, full)[0], [])

    def test_on_windows_a_lost_or_changed_user_file_and_other_residue_still_fail(self):
        root = 'C:\\Users\\a\\Paperboat'
        full = {root: {'': ('dir', 0, '-'), 'Inbox': ('dir', 0, '-'), 'Inbox/f.txt': ('file', 3, 'abc')}}
        gone = {root: {'': ('dir', 0, '-'), 'Inbox': ('dir', 0, '-')}}
        remaining, _ = I.allow_user_data(I.judge(full, gone, {f'{root}/Inbox'}), gone)
        self.assertTrue(any('is gone after pb uninstall' in problem for problem in remaining), remaining)
        changed = {root: {**full[root], 'Inbox/f.txt': ('file', 4, 'abd')}}
        remaining, _ = I.allow_user_data(I.judge(full, changed, {f'{root}/Inbox'}), changed)
        self.assertTrue(any('changed in pb uninstall' in problem for problem in remaining), remaining)
        beside = {root: {**full[root], 'state.db': ('file', 9, 'x')}}
        remaining, _ = I.allow_user_data(I.judge(full, beside, {f'{root}/Inbox'}), beside)
        self.assertTrue(any('beside the Inbox' in problem for problem in remaining), remaining)

    def test_anything_else_in_a_listing_is_an_error(self):
        for output in ('', 'R\tL2gvUGFwZXJib2F0\n', 'Access denied\nPBE2E-INBOX-READ\n',
                       'file\t1\tx\tL2g=\nPBE2E-INBOX-READ\n', 'R\tnot base64!\nPBE2E-INBOX-READ\n'):
            with self.subTest(output), self.assertRaises(V.SetupError):
                I.parse(output)


if __name__ == '__main__':
    unittest.main()
