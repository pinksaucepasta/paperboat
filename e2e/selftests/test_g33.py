"""G-33 must say FAIL for what a person would see go wrong, step by step, and its build mode must install exactly the
build it serves."""
import base64
import contextlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import time
import types
import unittest
from unittest import mock

from e2e.core import redact, runner, verdict as V
from e2e.fixtures import build, macsudo, windows_openssh
from e2e.platforms import base, guard, terminal as T
from e2e.suites.golden import g33_real_user as g33

INSTALL_SH = Path(__file__).resolve().parents[2] / 'cli' / 'tools' / 'install.sh'
INSTALL_PS1 = INSTALL_SH.with_name('install.ps1')
LINK = 'https://app.example.test/cli/authorize?code=WXYZ-2345'
# what a person's terminal shows: the sudo prompt, the approval link, the sign-in, the shell's mark
PERSON = '''import sys, time
def say(text): sys.stdout.write(text); sys.stdout.flush()
say("Installing Paperboat\\r\\n\\x1b[2KPassword:")
typed = b""
while not typed.endswith(b"\\r"): typed += sys.stdin.buffer.read(1)
say("\\r\\nOpen this link on any device to sign in and approve this computer:\\r\\n\\r\\n  %s\\r\\n\\r\\nCode: ABCD\\r\\n")
time.sleep(0.3)
say("Signed in as someone.\\r\\nPBE2E-END-%%d\\r\\n" %% (0 if typed.strip() == b"typed-secret-1" else 1))
''' % LINK


def terminal(script):
    return T.Terminal([sys.executable, '-c', script], 'a fake terminal', lambda result: None)


class Conversation(unittest.TestCase):
    def test_the_password_is_typed_at_the_prompt_and_the_link_is_registered_before_it_is_approved(self):
        window, order = terminal(PERSON), []
        self.addCleanup(window.kill)
        said = T.converse(window, 30, password='typed-secret-1', secret=lambda url: order.append(('secret', url)) or url,
                          approve=lambda url: order.append(('approve', url)))
        self.assertEqual((said['code'], said['prompts'], said['approved']), (0, 1, True))
        self.assertEqual(order, [('secret', LINK), ('approve', LINK)])

    def test_no_prompt_is_counted_as_none_and_a_closed_terminal_has_no_exit_status(self):
        window = terminal('print("Downloading")')
        self.addCleanup(window.kill)
        said = T.converse(window, 30, password='unused-secret')
        self.assertEqual((said['code'], said['prompts'], said['approved']), (None, 0, False))


# an interactive PowerShell whose installer throws, as in the first live Windows run: it echoes the line, runs it,
# gives the prompt back and only then reads the next line
POWERSHELL = r'''import select, sys, time
def say(text): sys.stdout.write(text); sys.stdout.flush()
def line():
    typed = b""
    while not typed.endswith(b"\r"): typed += sys.stdin.buffer.raw.read(1)
    return typed.decode().strip()
say("PS C:\\Users\\x> ")
command = line()
say(command + "\r\nDownloading...\r\n")
early = bool(select.select([sys.stdin.buffer.raw], [], [], 1.5)[0])
say("EARLY\r\n" if early else "")
say("Paperboat supports only Windows AMD64 and ARM64.\r\nAt line:33 char:198\r\n+ ... throw\r\n")
say("PS C:\\Users\\x> ")
status = line()
say(status + "\r\nPBE2E-END-1\r\nPS C:\\Users\\x> ")
time.sleep(30)
'''


class PowerShellThrows(unittest.TestCase):
    def test_the_status_is_asked_once_the_prompt_is_back_and_the_installers_error_is_the_reason(self):
        window = terminal(POWERSHELL)
        self.addCleanup(window.kill)
        T.wait_for(window, g33.WINDOWS_PROMPT, 30, 'prompt')
        typed_at = len(window.screen())
        started = time.monotonic()
        window.send('irm https://get.x | iex\r')
        said = T.converse(window, 60, status=g33.WINDOWS_STATUS, since=typed_at, settled=0.5)
        self.assertLess(time.monotonic() - started, 15)
        self.assertEqual((said['code'], said['approved']), (1, False))
        self.assertNotIn('EARLY', window.screen())
        self.assertNotIn('PBE2E', g33.WINDOWS_STATUS.split('"')[0])
        self.assertEqual(g33.installer_error(window.screen()),
                         'Paperboat supports only Windows AMD64 and ARM64. (At line:33 char:198)')
        # the quiet measured ends when the prompt came back, not when the status was typed
        self.assertLess(T.longest_gap(window.marks, window.output, started, said['finished'])[0], 5)

    def test_the_login_step_leads_with_that_error(self):
        said = []

        @contextlib.contextmanager
        def step(name, independent=False):
            try:
                yield
            except V.CheckFailed as problem:
                said.append(str(problem))

        def check(ok, why):
            if not ok:
                raise V.CheckFailed(why)

        t = types.SimpleNamespace(step=step, check=check, redact=lambda text: text, note=lambda *a: None,
                                  equal=lambda got, want, what: check(got == want, what))
        shown = 'irm x | iex\r\npb installer: could not reach GitHub\r\nPS C:\\> '
        window = types.SimpleNamespace(screen=lambda: shown, marks=[(100.1, 3)], output=b'abc')
        g33.judge_install(t, window, {'prompts': 0, 'approved': False, 'code': 1, 'finished': 100.2}, 100.0, False)
        self.assertEqual(len(said), 1)
        self.assertTrue(said[0].startswith("the installer said: 'pb installer: could not reach GitHub'"), said[0])


class Redaction(unittest.TestCase):
    def test_the_printed_link_is_hidden_even_when_nothing_registered_it(self):
        shown = redact.Redactor()('Open this link on any device to sign in and approve this computer:\r\n\r\n  '
                                  f'{LINK}\r\n\r\nCode: ABCD')
        self.assertNotIn('WXYZ', shown)
        self.assertIn('Code: ABCD', shown)


# What Windows' ConPTY really sends for pb's approval block (captured from a program making pb's own writes, in the
# window the row opens): no CR or LF, the cursor is put at column 1 of a row instead.
CONPTY = ('Open this link on any device to sign in and approve this computer:\x1b[5;1H  {link}\x1b[7;1HCode: {code} '
          '(the page shows the same code)\x1b[9;1H\x1b[?25h  [|] Waiting for approval (0s)\x1b[K\r'
          '  [/] Waiting for approval (0s)\x1b[K')
UNIX = ('Open this link on any device to sign in and approve this computer:\r\n\r\n  {link}\r\n\r\nCode: {code} '
        '(the page shows the same code)\r\n\r\n')
LONG_LINK = f'https://app.example.test/{"a" * 250}?code=WXYZ-2345'


class ConPty(unittest.TestCase):
    def shapes(self):
        for name, shape in (('conpty', CONPTY), ('unix', UNIX)):
            for link in (LINK, LONG_LINK):
                yield name, link, shape.format(link=link, code='WXYZ-2345')

    def test_the_link_is_found_and_never_half_of_it_wherever_the_output_is_cut(self):
        for name, link, raw in self.shapes():
            with self.subTest(name, length=len(link)):
                for end in range(len(raw) + 1):
                    found = re.search(T.APPROVAL, T.clean(raw[:end]))
                    if end >= raw.index(link) + len(link):
                        self.assertEqual(found and found[1], link, end)
                    else:
                        self.assertIsNone(found, f'cut at {end}: took part of the link')

    def test_nothing_has_to_follow_the_link(self):
        glued = f'Open this link on any device to sign in and approve this computer:  {LINK}Code: WXYZ-2345'
        self.assertEqual(re.search(T.APPROVAL, glued)[1], LINK)

    def test_a_link_without_a_whole_user_code_is_never_approved(self):
        for link in (LINK[:-1], 'https://app.example.test/cli/authorize', LINK.replace('2345', '23I5'),
                     LINK.replace('?code=', '?scope=')):
            with self.subTest(link[-14:]):
                shown = T.clean(CONPTY.format(link=link, code='WXYZ-2345'))
                self.assertIsNone(re.search(T.APPROVAL, shown))

    def test_converse_approves_the_whole_link_from_conpty_output_arriving_in_pieces(self):
        raw = CONPTY.format(link=LINK, code='WXYZ-2345') + '\x1b[11;1HPBE2E-END-0\r\n'
        shown = [T.clean(raw[:end]) for end in range(0, len(raw) + 7, 7)]
        window = types.SimpleNamespace(screen=lambda: shown.pop(0) if len(shown) > 1 else shown[0],
                                       ended=lambda: False, send=lambda text: None)
        approved = []
        with mock.patch.object(T.time, 'sleep'):
            said = T.converse(window, 30, approve=approved.append, secret=lambda value: value)
        self.assertEqual((approved, said['approved'], said['code']), ([LINK], True, 0))

    def test_the_link_and_the_code_are_hidden_in_raw_output_cut_anywhere_nothing_registered_them(self):
        for name, link, raw in self.shapes():
            with self.subTest(name, length=len(link)):
                for text in (raw, T.clean(raw)):
                    self.assertNotIn('WXYZ-2345', redact.Redactor()(text))
                    self.assertNotIn('app.example.test', redact.Redactor()(text))

    def test_conpty_rows_are_lines_in_the_evidence_and_in_the_last_line(self):
        raw = CONPTY.format(link=LINK, code='WXYZ-2345').encode()
        kept = T.timestamped([(101.0, len(raw))], raw, 100.0, str).splitlines()
        self.assertEqual([line.split('] ', 1)[1] for line in kept],
                         ['Open this link on any device to sign in and approve this computer:', f'  {LINK}',
                          'Code: WXYZ-2345 (the page shows the same code)', '  [|] Waiting for approval (0s)',
                          '  [/] Waiting for approval (0s)'])
        self.assertEqual(T.last_line(raw), '[/] Waiting for approval (0s)')

    def test_a_cursor_move_inside_a_row_is_not_a_line_end(self):
        self.assertEqual(T.clean('a\x1b[5;17Hb\x1b[12;10fc'), 'abc')
        self.assertEqual(T.clean('a\x1b[Hb\x1b[7Hc\x1b[8;1fd'), 'a\nb\nc\nd')

    def test_a_line_is_stamped_when_it_shows_not_when_the_bytes_before_it_arrived(self):
        chunks = [b'irm x | iex\r\n', b'\x1b[?25l', b'\x1b[m\x1b[', b'?25hInstalled pb', b' to C:\\pb\r\n']
        sizes = [sum(map(len, chunks[:index + 1])) for index in range(len(chunks))]
        kept = T.timestamped(list(zip((100.0, 100.4, 100.9, 118.0, 118.5), sizes)), b''.join(chunks), 100.0, str)
        self.assertEqual(kept.splitlines()[1], '[   +18.0s] Installed pb to C:\\pb')


class Quiet(unittest.TestCase):
    OUTPUT = b'step one\r\n\r[|] waiting 1s\r\n\x1b[32mdone\x1b[0m\r\n'

    def marks(self, *times):
        sizes = (10, 27, len(self.OUTPUT))
        return list(zip(times, sizes))

    def test_the_longest_time_with_nothing_new_and_the_line_before_it(self):
        seconds, shown = T.longest_gap(self.marks(101, 102, 114), self.OUTPUT, 100, 115)
        self.assertEqual((round(seconds), shown), (12, '[|] waiting 1s'))

    def test_silence_before_the_first_and_after_the_last_output_counts(self):
        self.assertEqual(round(T.longest_gap(self.marks(113, 114, 115), self.OUTPUT, 100, 116)[0]), 13)
        self.assertEqual(round(T.longest_gap(self.marks(101, 102, 103), self.OUTPUT, 100, 120)[0]), 17)

    def test_the_kept_transcript_has_times_and_no_secret_even_across_chunks_and_colours(self):
        redactor = redact.Redactor()
        redactor.add('SECRETVALUE123')
        raw = b'link SECRET\x1b[0mVALUE123\r\nnext\r\n'
        kept = T.timestamped([(100.0, 9), (103.0, len(raw))], raw, 100.0, redactor)
        self.assertNotIn('VALUE123', kept)
        self.assertEqual(kept.splitlines()[1], '[    +3.0s] next')


class NothingNew(unittest.TestCase):
    """Only a visible change ends a silence. The sequences are those a Windows ConPTY and a Mac's pty sent in real G-33
    runs; each case leaves 15 s between the one-liner and the next thing a person could see."""

    SPINNER = '  [|] Waiting for approval (0s)'
    # what a window can be sent while showing nothing new
    CONPTY_TRAFFIC = ['\x1b[?25l', '\x1b[?25h', '\x1b[m', '\x1b]0;Administrator: powershell\x07', '\x1b[K', '\r',
                      '\r\n', '\x1b[5;1H', '\x1b[?25l\x1b[3;1H' + SPINNER + '\x1b[K\x1b[?25h',
                      '\x1b[?25l\x1b[H\x1b[2J\x1b[Hirm x | iex\r\n\r\n' + SPINNER + '\x1b[K\x1b[?25h',
                      '\x1b[3;1H' + SPINNER[:12], SPINNER[12:] + '\x1b[K', '\x1b[3;1H\x1b[K', '\x1b[3;1H' + SPINNER]
    MAC_TRAFFIC = ['\r\x1b[2K' + SPINNER, '\x1b[?25l', '\x1b[?25h', '\x1b[0m', '\r', '\r\x1b[2K', SPINNER,
                   '\x1b]0;pb\x1b\\', '\x1b[', '0m', '\x07', '\r\x1b[K' + SPINNER[:9], '\r' + SPINNER]

    def gap(self, first, traffic, last, every=1.0, until=15.0):
        output, marks = bytearray(), []

        def arrive(at, text):
            output.extend(text.encode())
            marks.append((at, len(output)))
        arrive(100.0, first)
        at, index = 100.0, 0
        while at + every < 100.0 + until:
            at += every
            arrive(at, traffic[index % len(traffic)])
            index += 1
        arrive(100.0 + until, last)
        return T.longest_gap(marks, output, 100.0, 100.0 + until + 0.1)

    def paths(self):
        yield ('windows', f'irm x | iex\r\n\r\n\x1b[3;1H{self.SPINNER}\x1b[K', self.CONPTY_TRAFFIC,
               '\x1b[4;1HInstalled pb')
        yield 'mac', f'curl x | sh\r\n\r{self.SPINNER}', self.MAC_TRAFFIC, '\r\nInstalled pb'

    def test_traffic_that_shows_nothing_new_does_not_end_a_silence(self):
        for name, first, traffic, last in self.paths():
            with self.subTest(name):
                seconds, shown = self.gap(first, traffic, last)
                self.assertAlmostEqual(seconds, 15.0)
                self.assertEqual(shown, self.SPINNER.strip())

    def test_and_the_row_fails_for_it_on_both_paths(self):
        for name, first, traffic, last in self.paths():
            with self.subTest(name):
                output, marks = bytearray(), []
                for index, text in enumerate([first, *traffic, last]):
                    output.extend(text.encode())
                    marks.append((100.0 + index * 15.0 / (len(traffic) + 1), len(output)))
                window = types.SimpleNamespace(screen=lambda: T.clean(output.decode()), marks=marks, output=output)
                t = mock.MagicMock()
                t.redact = str
                failed = []

                @contextlib.contextmanager
                def step(title, **_):
                    try:
                        yield
                    except V.CheckFailed as problem:
                        failed.append((title, str(problem)))
                t.step = step
                t.check = lambda ok, why: None if ok else (_ for _ in ()).throw(V.CheckFailed(why))
                t.equal = lambda a, b, why: None
                g33.judge_install(t, window, {'prompts': 1, 'approved': True, 'code': 0, 'finished': 115.1}, 100.0,
                                  False)
                self.assertTrue(any('nothing new' in title and '15.' in why for title, why in failed), failed)

    def test_a_moving_spinner_or_counter_ends_it_every_time(self):
        frames = {'spinner': [f'  [{mark}] Waiting for approval (0s)' for mark in '/-\\|'],
                  'counter': [f'  [|] Waiting for approval ({second}s)' for second in range(1, 40)]}
        for kind, lines in frames.items():
            for name, first, _, last in self.paths():
                redraw = (lambda line: f'\x1b[3;1H{line}\x1b[K') if name == 'windows' else \
                    (lambda line: f'\r\x1b[2K{line}')
                with self.subTest(f'{name} {kind}'):
                    self.assertAlmostEqual(self.gap(first, [redraw(line) for line in lines], last)[0], 1.0)

    def test_new_text_ends_it_even_when_it_repeats_a_line_further_down(self):
        for traffic in (['\r\nretrying'], ['.']):  # a line printed again, and dots that grow
            with self.subTest(traffic):
                self.assertAlmostEqual(self.gap('start\r\n', traffic, '\r\nend', every=2.0)[0], 2.0, delta=1.0)

    def test_scrolling_blank_lines_and_clearing_are_not_new(self):
        for traffic in (['\r\n'], ['\x1b[2J'], ['\x1b[H\x1b[J'], ['\x1b[2K']):
            with self.subTest(traffic):
                self.assertAlmostEqual(self.gap('one\r\ntwo', traffic, '\r\nthree')[0], 15.0)

    def test_a_repaint_after_the_window_scrolled_is_placed_by_the_rows_conpty_announced(self):
        screen = T.Screen()
        screen.feed(b'\x1b[8;45;250t' + b''.join(b'line %d\r\n' % number for number in range(60)) + b'prompt')
        # row 45 of the window is its last: the same text there again is nothing new, whatever scrolled off above
        self.assertFalse(screen.feed(b'\x1b[?25l\x1b[45;1Hprompt\x1b[K\x1b[?25h'))
        self.assertFalse(screen.feed(b'\x1b[44;1Hline 59\x1b[K'))
        self.assertTrue(screen.feed(b'\x1b[45;1Hprompt, answered\x1b[K'))

    def test_text_cut_inside_a_character_or_a_sequence_is_read_whole(self):
        raw = 'caf\u00e9 \x1b[32mdone\x1b[0m \x1b]0;title\x1b\\'.encode()
        for cut in range(len(raw) + 1):
            screen = T.Screen()
            screen.feed(raw[:cut])
            screen.feed(raw[cut:])
            self.assertEqual([line.rstrip() for line in screen.rows], ['caf\u00e9 done'], cut)


class Judged(unittest.TestCase):
    """Each way a person's install goes wrong fails its own step and no other."""

    def judge(self, prompts=1, quiet=1.0, approved=True, code=0, screen='Signed in as someone.', with_sudo=True):
        failed = []

        @contextlib.contextmanager
        def step(name, independent=False):
            try:
                yield
            except V.CheckFailed:
                failed.append(name)

        def check(ok, why):
            if not ok:
                raise V.CheckFailed(why)

        t = types.SimpleNamespace(step=step, check=check, redact=lambda text: text, note=lambda *a: None,
                                  equal=lambda got, want, what: check(got == want, what))
        window = types.SimpleNamespace(screen=lambda: screen, marks=[(100.1, 3), (100.1 + quiet, 6)], output=b'abc\ndef')
        said = {'prompts': prompts, 'approved': approved, 'code': code, 'finished': 100.2 + quiet}
        g33.judge_install(t, window, said, 100.0, with_sudo)
        return failed

    def test_a_good_install_passes(self):
        self.assertEqual(self.judge(), [])

    def test_no_sudo_prompt_fails_only_the_sudo_step(self):
        self.assertEqual(self.judge(prompts=0), ['sudo asks for the password at the terminal'])

    def test_a_silent_gap_fails_only_the_progress_step(self):
        self.assertEqual(self.judge(quiet=g33.SILENCE), ['install and pairing never show nothing new for more than 10 s'])

    def test_not_signed_in_fails_the_login_step(self):
        for how in ({'approved': False}, {'code': 1}, {'code': None}, {'screen': 'nothing'}):
            with self.subTest(how=how):
                self.assertEqual(self.judge(**how), ['the one-liner ends signed in through the browser approval'])

    def test_pb_not_found_in_the_new_shell_says_so_with_the_path(self):
        said = []
        t = types.SimpleNamespace(redact=lambda text: text, equal=lambda got, want, what: said.append((got, what)))
        window = types.SimpleNamespace(screen=lambda: 'x % echo "PBE2E-PATH=$PATH"; pb status\r\n'
                                       'PBE2E-PATH=/usr/bin:/bin\r\nzsh: command not found: pb\r\nPBE2E-END-127\r\n')
        g33.judge_new_shell(t, window, {'code': 127})
        self.assertIn('PATH there is /usr/bin:/bin', said[0][1])
        self.assertIn('command not found: pb', said[0][1])


class Published(unittest.TestCase):
    def test_a_controller_that_cannot_name_the_latest_release_goes_on(self):
        problems = (V.SetupError('not signed in'), FileNotFoundError('gh'), subprocess.TimeoutExpired('gh', 90))
        for problem in problems:
            with self.subTest(problem=type(problem).__name__):
                notes = []
                with mock.patch.object(build, 'latest_release', side_effect=problem):
                    g33.note_published(types.SimpleNamespace(note=lambda *note: notes.append(note)), 'https://get.x')
                self.assertIn('not read', notes[0][1])


class Setup(unittest.TestCase):
    def test_a_user_whose_password_was_never_asked_for_is_a_setup_failure(self):
        for shown, refused in (('nothing asked', True), ('User password:', False)):
            with self.subTest(shown=shown):
                device = mock.MagicMock()
                device.terminal.return_value.screen.return_value = shown
                person = g33.Person(mock.MagicMock(redact=lambda text: text, secret=lambda value: value), device)
                if refused:
                    self.assertRaises(V.SetupError, person.create)
                else:
                    person.create()


class PathChanges(unittest.TestCase):
    """The sabotage and the leftover check know what the install added only by what changed, whatever marks it."""
    BLOCK = '# >>> anything at all >>>\nexport PATH="$HOME/anything/bin:$PATH"\n# <<< anything at all <<<\n'

    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.home = Path(os.path.realpath(folder.name), 'home')
        self.home.mkdir()
        (self.home / '.profile').write_text('alias a=b\n')
        tools = Path(folder.name, 'tools')
        tools.mkdir()
        (tools / 'sudo').write_text('#!/bin/sh\n[ "$1" = -n ] && shift\nexec "$@"\n')  # as this user, in the temp dir
        (tools / 'sudo').chmod(0o755)
        path = f'{tools}:{os.environ["PATH"]}'

        def sh(script, **_how):
            done = subprocess.run(['sh', '-c', script], capture_output=True, text=True, timeout=60,
                                  env={'PATH': path, 'HOME': str(self.home)})
            return base.Result(done.returncode, done.stdout, done.stderr, 0.1, script)
        self.device = types.SimpleNamespace(sh=sh)
        patcher = mock.patch.object(g33, 'SYSTEM_FILES', (f'{self.home.parent}/paths.d/*',))
        patcher.start()
        self.addCleanup(patcher.stop)
        (self.home.parent / 'paths.d').mkdir()

    def state(self):
        return g33.startup_state(self.device, str(self.home))

    def install(self):
        (self.home / '.zshrc').write_text(self.BLOCK)
        (self.home / '.profile').write_text('alias a=b\n' + self.BLOCK)
        (self.home.parent / 'paths.d' / 'any-name').write_text(f'{self.home}/anything/bin\n')

    def test_the_sabotage_puts_back_exactly_what_the_install_changed(self):
        before = self.state()
        self.install()
        changed = g33.take_back(self.device, before, self.state())
        self.assertEqual(len(changed), 3, changed)
        self.assertEqual(self.state(), before)
        self.assertEqual((self.home / '.profile').read_text(), 'alias a=b\n')
        self.assertFalse((self.home / '.zshrc').exists())

    def test_nothing_changed_is_nothing_to_take_back_and_no_proof(self):
        before = self.state()
        self.assertEqual(g33.take_back(self.device, before, self.state()), [])
        self.assertRaises(V.SetupError, g33.nothing_to_take_back)

    def test_what_uninstall_leaves_in_a_startup_file_is_named(self):
        before = self.state()
        self.install()
        left = g33.still_added(before, self.state())
        self.assertEqual(len(left), 3, left)
        self.assertIn('export PATH', ' '.join(left))
        # a good uninstall: its lines are gone; an emptied file may stay
        (self.home / '.zshrc').write_text('\n')
        (self.home / '.profile').write_text('alias a=b\n')
        (self.home.parent / 'paths.d' / 'any-name').unlink()
        self.assertEqual(g33.still_added(before, self.state()), [])

    def test_a_user_line_taken_by_uninstall_is_named(self):
        before = self.state()
        (self.home / '.profile').write_text('')
        self.assertIn('lost lines', g33.still_added(before, self.state())[0])


class WindowsPath(unittest.TestCase):
    BEFORE = ['Machine|C:\\Windows', 'User|C:\\tools']

    def test_only_the_added_entries_are_taken_out_of_their_scope(self):
        now = self.BEFORE + ['Machine|C:\\Program Files\\X\\bin']
        added = g33.added_entries(self.BEFORE, now)
        self.assertEqual(added, ['Machine|C:\\Program Files\\X\\bin'])
        ran = []
        device = types.SimpleNamespace(sh=lambda script, **_: ran.append(script) or base.Result(0, '', ''))
        g33.windows_take_back(device, added)
        self.assertEqual(len(ran), 1)
        self.assertIn("'C:\\Program Files\\X\\bin'", ran[0])
        self.assertIn("'Machine'", ran[0])
        self.assertNotIn("'User'", ran[0])

    def test_an_entry_left_after_uninstall_is_a_leftover_of_the_ordinary_check(self):
        device = types.SimpleNamespace(remaining_after_uninstall=lambda sessions=0: ['binary x'])
        g33.judge_path_after_uninstall(device, self.BEFORE, windows_openssh.Proof(mock.MagicMock(), device))
        with mock.patch.object(g33, 'windows_path', lambda device: self.BEFORE + ['User|C:\\pb']):
            self.assertEqual(device.remaining_after_uninstall(1), ['binary x', 'PATH entry User|C:\\pb'])
        with mock.patch.object(g33, 'windows_path', lambda device: self.BEFORE):
            self.assertEqual(device.remaining_after_uninstall(), ['binary x'])


class OpenSshAllowance(unittest.TestCase):
    """Only the OpenSSH Paperboat installed in this cell, and only its one PATH entry, may stay."""
    ENTRY = 'Machine|C:\\Program Files\\OpenSSH\\'
    OWN_BIN = 'Machine|C:\\Program Files\\Paperboat\\bin'
    BEFORE = ['Machine|C:\\Windows\\System32\\OpenSSH\\', 'User|C:\\tools']

    def setUp(self):
        self.began, self.until = '2026-12-01T08:53:00.1234567Z', '2026-12-01T08:56:00.0000001Z'
        self.folder = 'False'
        self.records = [self.record('2026-12-01T08:54:10.123456789Z', '2026-12-01T08:54:50.5Z')]
        self.own, self.writes = None, False  # openssh-install.json, and whether the build is known to write it
        self.version = '10.0.0.0'
        self.signature = 'Valid\tCN=Microsoft Corporation, O=Microsoft Corporation, C=US'
        self.code, self.t = 0, mock.MagicMock()
        self.device = types.SimpleNamespace(sh=self.sh, remaining_after_uninstall=lambda sessions=0: [])

    @staticmethod
    def record(first, second, schema='paperboat.windows-openssh-firewall/v1'):
        return json.dumps({'schema': schema, 'before': {'captured_at': first}, 'after': {'captured_at': second},
                           'owned': []}).encode()

    def sh(self, script, **_):
        if script == windows_openssh.BEFORE:
            rows, code = [f'now\t{self.began}', f'folder\t{self.folder}'], 0
        elif script == windows_openssh.RECORD:
            rows = [f'now\t{self.until}'] + [f'firewall\t{base64.b64encode(raw).decode()}' for raw in self.records]
            if self.own is not None:
                rows.append(f'installed\t{base64.b64encode(self.own).decode()}')
            code = self.code
        else:
            self.assertEqual(script, windows_openssh.PACKAGE)
            rows, code = [f'now\t{self.until}'], 0
            if self.version:
                rows += [f'version\t{self.version}', f'signature\t{self.signature}']
        end = [] if code else ['PBE2E-OPENSSH-READ']
        return base.Result(code, ''.join(row + '\r\n' for row in rows + end), 'Access is denied' if code else '')

    def left(self, added=None, before=None, read=True):
        before = self.BEFORE if before is None else before
        proof = windows_openssh.Proof(self.t, self.device, self.writes)
        proof.before_install(before)
        g33.judge_path_after_uninstall(self.device, before, proof)
        if read:
            proof.read_record()
        after = before + ([self.ENTRY] if added is None else added)
        with mock.patch.object(g33, 'windows_path', lambda device: after):
            return self.device.remaining_after_uninstall()

    def refused(self, why, **how):
        left = self.left(**how)
        self.assertEqual(len(left), 1, left)
        self.assertTrue(left[0].startswith(f'PATH entry {self.ENTRY} (not allowed to stay: '), left[0])
        self.assertIn(why, left[0])
        self.assertNotIn('allowed_leftover', [call.args[0] for call in self.t.note.call_args_list])

    def test_allowed_when_paperboat_installed_it_here_and_it_says_so(self):
        self.assertEqual(self.left(), [])
        key, said = self.t.note.call_args.args
        self.assertEqual(key, 'allowed_leftover')
        for part in ('OpenSSH 10.0.0.0', self.ENTRY, 'Paperboat installed them in this cell'):
            self.assertIn(part, said)

    def test_any_other_entry_still_fails_beside_the_allowed_one(self):
        other = 'Machine|C:\\Program Files\\Other\\bin'
        self.assertEqual(self.left([self.ENTRY, self.OWN_BIN, other]),
                         [f'PATH entry {self.OWN_BIN}', f'PATH entry {other}'])

    def test_a_second_copy_or_another_spelling_or_scope_is_not_the_allowed_entry(self):
        self.assertEqual(self.left([self.ENTRY, self.ENTRY]), [f'PATH entry {self.ENTRY}'])
        for other in (self.ENTRY.rstrip('\\'), self.ENTRY.replace('Machine|', 'User|'), self.ENTRY + 'bin'):
            with self.subTest(other):
                self.setUp()
                self.assertEqual(self.left([other]), [f'PATH entry {other}'])

    def test_openssh_that_was_there_before_is_not_ours_whatever_the_install_changed(self):
        self.folder = 'True'  # and Paperboat's installer then ran over it: a fresh record and a new entry
        self.refused('already had the folder')
        self.setUp()
        self.refused('already had its PATH entry', before=self.BEFORE + ['User|c:\\program files\\openssh'])

    def test_a_record_that_is_not_an_install_of_this_cell_proves_nothing(self):
        same = '2026-12-01T08:54:10.5Z'
        cases = {'one moment twice': self.record(same, same),
                 'not of this cell': self.record('2026-12-01T07:00:00Z', '2026-12-01T07:00:40Z'),
                 'has the schema': self.record('2026-12-01T08:54:10Z', '2026-12-01T08:54:50Z', 'other/v2')}
        for why, raw in cases.items():
            with self.subTest(why):
                self.setUp()
                self.records = [raw]
                self.refused(why)

    def test_a_later_end_than_the_read_or_a_reversed_pair_proves_nothing(self):
        for first, second in (('2026-12-01T08:54:10Z', '2026-12-01T08:59:00Z'),
                              ('2026-12-01T08:54:50Z', '2026-12-01T08:54:10Z')):
            with self.subTest(second):
                self.setUp()
                self.records = [self.record(first, second)]
                self.refused('not of this cell')

    def test_an_unreadable_or_missing_record_fails(self):
        self.code = 1
        self.refused('could not be read')
        self.setUp()
        for raw in (b'not json', b'{}', self.record('yesterday', 'today'), b'[]'):
            with self.subTest(raw[:20]):
                self.setUp()
                self.records = [raw]
                self.refused('could not be read' if raw != b'{}' else 'has the schema')
        self.setUp()
        self.records = []
        self.refused('no install record')
        self.setUp()
        self.refused('not read before pb uninstall', read=False)

    def test_what_stays_has_to_be_that_package(self):
        cases = {'no sshd.exe': {'version': ''}, "version '9.5.0.0'": {'version': '9.5.0.0'},
                 'not validly signed': {'signature': 'HashMismatch\tCN=Microsoft Corporation'},
                 'validly signed by Microsoft': {'signature': 'Valid\tCN=Someone Else'}}
        for why, change in cases.items():
            with self.subTest(why):
                self.setUp()
                vars(self).update(change)
                self.refused(why)

    @staticmethod
    def installed(**change):
        record = {'schema': 1, 'version': '10.0.0.0', 'install_root': 'C:\\Program Files\\OpenSSH',
                  'installed_at': '2026-12-01T08:54:30.987654321Z', **change}
        return json.dumps({key: value for key, value in record.items() if value is not None}).encode()

    def said(self):
        return self.t.note.call_args.args[1]

    def test_the_products_own_record_of_this_cell_is_the_proof(self):
        for writes in (True, False):
            with self.subTest(writes=writes):
                self.setUp()
                self.own, self.writes, self.records = self.installed(), writes, []
                self.assertEqual(self.left(), [])
                self.assertIn('(openssh-install.json; neither was there before)', self.said())

    def test_a_record_that_says_anything_else_proves_nothing_whatever_the_firewall_state_says(self):
        cases = {'not of this cell': self.installed(installed_at='2026-11-30T10:00:00Z'),
                 'is of 2026-12-01T09:30:00': self.installed(installed_at='2026-12-01T09:30:00Z'),
                 'has the schema \'2\'': self.installed(schema=2), 'has the schema \'1\'': self.installed(schema='1'),
                 'has the schema \'True\'': self.installed(schema=True),
                 'another folder': self.installed(install_root='D:\\OpenSSH'),
                 'names version': self.installed(version='9.8.0.0'),
                 'KeyError': self.installed(installed_at=None), 'JSONDecodeError': b'{', 'ValueError': self.installed(
                     installed_at='today'), 'AttributeError': b'[1]'}
        for why, own in cases.items():
            for writes in (True, False):
                with self.subTest(why, writes=writes):
                    self.setUp()
                    self.assertTrue(self.records, 'a good firewall-state.json stands beside it')
                    self.own, self.writes = own, writes
                    self.refused(why)

    def test_a_build_that_writes_the_record_and_left_none_did_not_install_it(self):
        self.writes = True
        self.refused('there was none before pb uninstall')

    def test_a_build_not_known_to_write_it_falls_back_and_says_so(self):
        self.assertEqual(self.left(), [])
        self.assertIn('firewall-state.json of its install; this build is not known to write openssh-install.json',
                      self.said())

    def test_the_record_does_not_lift_the_other_conditions(self):
        for why, change in {'already had the folder': {'folder': 'True'}, "version '9.5.0.0'": {'version': '9.5.0.0'},
                            'validly signed': {'signature': 'Valid\tCN=Someone Else'},
                            'could not be read': {'code': 1}}.items():
            with self.subTest(why):
                self.setUp()
                self.own, self.writes = self.installed(), True
                vars(self).update(change)
                self.refused(why)
        self.setUp()
        self.own, self.writes = self.installed(), True
        self.assertEqual(self.left([self.ENTRY, self.OWN_BIN, self.ENTRY]),
                         [f'PATH entry {self.OWN_BIN}', f'PATH entry {self.ENTRY}'])

    def test_whether_a_build_writes_the_record_is_read_from_its_source(self):
        with tempfile.TemporaryDirectory() as directory:
            def git(*arguments, check=True):
                return subprocess.run(['git', '-C', directory, '-c', 'user.name=t', '-c', 'user.email=t@t.invalid',
                                       *arguments], capture_output=True, text=True, check=check, timeout=30)

            def commit(name, text):
                path = Path(directory) / 'cli' / 'internal' / 'windowsopenssh' / name
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text(text)
                git('add', '-A')
                git('commit', '--quiet', '-m', name)
                return git('rev-parse', 'HEAD').stdout.strip()
            git('init', '--quiet')
            before = commit('setup.go', 'package windowsopenssh\n')
            only_a_test = commit('install_record_test.go', 'var name = "openssh-install.json"\n')
            writes = commit('install_record.go', 'const InstallRecordName = "openssh-install.json"\n')
            with mock.patch.object(build, 'git', git):
                self.assertEqual([windows_openssh.writes_record(sha) for sha in (before, only_a_test, writes)],
                                 [False, False, True])
                with self.assertRaises(subprocess.CalledProcessError):
                    windows_openssh.writes_record('0' * 40)

    def test_the_report_lists_the_allowance(self):
        with tempfile.TemporaryDirectory() as directory:
            record = {'id': 'G-33', 'platform': 'windows', 'copy': 1, 'verdict': V.PASS,
                      'notes': {'allowed_leftover': 'Microsoft OpenSSH 10.0.0.0 stays'}}
            runner.write_report(directory, [record], 1)
            report = (Path(directory) / 'report.md').read_text()
        self.assertIn('## Allowed to stay after pb uninstall\n- G-33 windows #1: Microsoft OpenSSH 10.0.0.0 stays',
                      report)


class SudoRule(unittest.TestCase):
    """The throwaway user is made to type a password by one file of their own, which never stays behind."""
    USER = 'pbe2eab12cd'

    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        root = Path(os.path.realpath(folder.name))
        self.etc, self.cell, tools = root / 'sudoers.d', root / 'cell', root / 'tools'
        for made in (self.etc, self.cell, tools):
            made.mkdir()
        self.valid, self.last_wins = True, True
        (tools / 'sudo').write_text('#!/bin/sh\n[ "$1" = -n ] && shift\ncase $1 in\n  chown) exit 0 ;;\n'
                                    f'  mktemp) exec mktemp {root}/new.XXXXXX ;;\n'
                                    f'  visudo) [ ! -e {root}/invalid ] ; exit ;;\nesac\nexec "$@"\n')
        (tools / 'sudo').chmod(0o755)
        self.root, path = root, f'{tools}:{os.environ["PATH"]}'

        def sh(script, **_how):
            if '/usr/bin/sudo -n /usr/bin/true' in script:  # sudo's own answer for the throwaway user
                asks = self.last_wins and any(self.etc.iterdir())
                return base.Result(1, '', 'sudo: a password is required', 0.1, script) if asks \
                    else base.Result(0, '', '', 0.1, script)
            done = subprocess.run(['sh', '-c', script.replace('/etc/sudoers.d', str(self.etc))], capture_output=True,
                                  text=True, timeout=60, env={'PATH': path})
            return base.Result(done.returncode, done.stdout, done.stderr, 0.1, script)
        self.sh = sh
        self.host = types.SimpleNamespace(claimed_as='macpool-1', run=sh)
        self.device = types.SimpleNamespace(sh=sh, host=self.host)
        self.t = types.SimpleNamespace(dir=self.cell)
        self.rule = self.etc / f'zzzz_{self.USER}'

    def test_the_rule_names_only_that_user_sorts_last_and_is_read_only(self):
        macsudo.require_password(self.t, self.device, self.USER)
        self.assertEqual(self.rule.read_text(), f'{self.USER} ALL=(ALL) PASSWD: ALL\n')
        self.assertEqual(self.rule.stat().st_mode & 0o777, 0o440)
        self.assertGreater(self.rule.name, max('runner', 'zz-ci', 'Z', '99-nopasswd'))
        self.assertNotIn('.', self.rule.name)  # sudo skips such a file
        self.assertTrue((self.cell / macsudo.NOTE).is_file())
        macsudo.remove(self.sh, self.cell, self.USER)
        self.assertEqual((list(self.etc.iterdir()), (self.cell / macsudo.NOTE).exists()), ([], False))

    def test_a_rule_visudo_refuses_never_reaches_sudoers_d(self):
        (self.root / 'invalid').write_text('')
        self.assertRaises(V.SetupError, macsudo.require_password, self.t, self.device, self.USER)
        self.assertEqual(list(self.etc.iterdir()), [])
        self.assertEqual(list(self.root.glob('new.*')), [])

    def test_a_rule_that_does_not_win_fails_loudly(self):
        self.last_wins = False
        with self.assertRaisesRegex(V.SetupError, 'still does not ask'):
            macsudo.require_password(self.t, self.device, self.USER)

    def test_only_this_harness_files_are_ever_named(self):
        for user in ('runner', 'pbe2e', 'pbe2eab12cd/../runner', 'pbe2eab12cd ALL'):
            with self.subTest(user=user):
                self.assertRaises(V.SetupError, macsudo.path_for, user)

    def test_the_run_removes_what_a_killed_cell_left_and_nothing_else(self):
        macsudo.require_password(self.t, self.device, self.USER)
        (self.etc / 'runner').write_text('keep')
        said = []
        with mock.patch.object(guard, 'require_wipeable'):
            self.assertIsNone(macsudo.sweep(self.cell, said.append, golden_host=lambda name: self.host))
        self.assertEqual([path.name for path in self.etc.iterdir()], ['runner'])
        self.assertIn('removed', said[0])
        self.assertIsNone(macsudo.sweep(self.cell, said.append, golden_host=self.fail))  # nothing noted, nothing run

    def test_a_note_naming_anything_else_or_a_gone_mac_is_reported_and_removes_nothing(self):
        (self.etc / 'runner').write_text('keep')
        (self.cell / macsudo.NOTE).write_text('{"host": "macpool-1", "file": "/etc/sudoers.d/runner"}')
        self.assertIn('LEFT BEHIND', macsudo.sweep(self.cell, lambda text: None, golden_host=lambda name: self.host))
        self.assertTrue((self.etc / 'runner').exists())
        macsudo.require_password(self.t, self.device, self.USER)

        def gone(name):
            raise V.SetupError('no such runner')
        self.assertIn('no such runner', macsudo.sweep(self.cell, lambda text: None, golden_host=gone))
        self.assertTrue((self.cell / macsudo.NOTE).is_file())


class PersonsUninstall(unittest.TestCase):
    """The throwaway user never received a file: ~/Paperboat must be gone; pb's own cache is a leftover like any."""

    HOME = '/Users/pbe2e000000'
    EMPTY = {HOME + '/Paperboat': {'': ('dir', 0, '-'), 'Inbox': ('dir', 0, '-')}}

    def person(self):
        person = g33.Person(mock.MagicMock(), mock.MagicMock(LEFTOVERS='true'))
        person.home = self.HOME
        return person

    def test_the_leftover_scan_leaves_the_folder_to_the_inbox_rule(self):
        person = self.person()
        found = f'{self.HOME}/Paperboat\n{self.HOME}/Library/Caches/paperboat\n'
        person.device.sh.return_value.ok.return_value.stdout = found
        with mock.patch.object(person.device, 'sh', side_effect=lambda script, **_: mock.Mock(
                **{'ok.return_value.stdout': found if ' find ' in script else ''})):
            self.assertEqual(person.leftovers(), [f'in their home {self.HOME}/Library/Caches/paperboat'])

    def check(self, after, before=EMPTY):
        person = self.person()
        person.device.sh.return_value.code = 0
        person.t.tag = 'x'
        window, order = mock.MagicMock(), []
        window.screen.return_value = '{"inbox_preserved":true,"uninstalled":true}'
        window.send.side_effect = lambda text: order.append('typed')
        with mock.patch.object(g33.uninstall, 'not_wanted', return_value=None), \
                mock.patch.object(person, 'save_logs', lambda: order.append('save pb logs')), \
                mock.patch.object(g33.uninstall, 'keep') as kept, mock.patch.object(g33.time, 'sleep'), \
                mock.patch.object(g33.T, 'converse', return_value={'code': 0}), \
                mock.patch.object(g33.uninstall_inbox, 'read', side_effect=[before, after]) as read, \
                mock.patch.object(person, 'shell', return_value=window), \
                mock.patch.object(person, 'leftovers', return_value=[]):
            person._uninstall_check()
        self.assertEqual([call.kwargs for call in read.call_args_list], [{'home': self.HOME}] * 2)
        if not isinstance(before, Exception):
            self.assertIn('inbox-person.log', [call.args[1] for call in kept.call_args_list])
        window.send.assert_called_once()  # pb uninstall was typed
        self.assertEqual(order, ['save pb logs', 'typed'])
        return person.t

    def test_what_a_failed_install_left_is_saved_though_there_is_no_uninstall_to_check(self):
        person = self.person()
        person.device.sh.return_value.code = 1  # no pb binary in their home
        with mock.patch.object(person, 'save_logs') as save:
            person._uninstall_check()
        save.assert_called_once_with()

    def test_gone_is_clean(self):
        t = self.check({})
        t.cleanup_failure.assert_not_called()
        t.cleanup_unverified.assert_not_called()

    def test_a_listing_that_cannot_be_made_never_stops_the_uninstall_and_never_passes(self):
        t = self.check({}, before=V.SetupError('no listing'))
        t.cleanup_failure.assert_not_called()
        self.assertIn('no listing', t.cleanup_unverified.call_args.args[1])

    def test_an_empty_inbox_left_behind_fails(self):
        t = self.check(self.EMPTY)
        self.assertIn('left behind although the Inbox held no user file', t.cleanup_failure.call_args.args[1])


class BuildMode(unittest.TestCase):
    def test_only_where_it_downloads_from_changes(self):
        script = INSTALL_SH.read_text()
        pointed = g33.point_at(script, '/tmp/release', 'paperboat-release namespaces="paperboat-release" ssh-ed25519 AAAA')
        changed = [new for old, new in zip(script.splitlines(), pointed.splitlines()) if old != new]
        self.assertEqual(len(script.splitlines()), len(pointed.splitlines()))
        self.assertEqual(len(changed), 4, changed)
        self.assertIn('release_url="file:///tmp/release"', pointed)

    def test_an_installer_that_changed_is_refused(self):
        with self.assertRaises(V.SetupError):
            g33.point_at(INSTALL_SH.read_text().replace('release_url=', 'other_url='), '/tmp/release', 'k')

    def test_on_windows_too_only_where_it_downloads_from_changes(self):
        script = INSTALL_PS1.read_text()
        signers = 'paperboat-release namespaces="paperboat-release" ssh-ed25519 AAAA'
        pointed = g33.point_at_ps1(script, r"C:\Users\o'x\release-1", signers)
        changed = [new for old, new in zip(script.splitlines(), pointed.splitlines()) if old != new]
        self.assertEqual(len(script.splitlines()), len(pointed.splitlines()))
        self.assertEqual(len(changed), 5, changed)
        self.assertIn(r"$releaseUrl = 'C:\Users\o''x\release-1'", pointed)
        self.assertNotIn('Invoke-WebRequest -UseBasicParsing -Uri $Url', pointed)
        self.assertIn('Copy-Item -LiteralPath $Url -Destination $Output', pointed)
        with self.assertRaises(V.SetupError):
            g33.point_at_ps1(script.replace('$releaseUrl = ', '$other = '), 'C:\\r', signers)

    def test_the_windows_release_is_signed_over_exactly_what_is_served(self):
        written, served = {}, []
        device = mock.MagicMock()
        device.workdir = 'C:\\w'
        device.path = lambda *parts: '\\'.join(parts)
        device.write = lambda path, data: written.update({path.rsplit('\\', 1)[1]: data})
        device.serve_http = lambda body: served.append(body) or 4321
        with tempfile.TemporaryDirectory() as folder:
            Path(folder, 'pb-windows-amd64.exe').write_bytes(b'MZ-test')
            git = lambda *a, **k: types.SimpleNamespace(stdout=INSTALL_PS1.read_text())
            with mock.patch.object(build, 'manifest', lambda: Path(folder, 'manifest.json')), \
                    mock.patch.object(build, 'info', lambda: {'commit': 'abc'}), mock.patch.object(build, 'git', git):
                url = g33.serve_windows_build(mock.MagicMock(), device)
            digest = build.digest(Path(folder, 'pb-windows-amd64.exe'))
        self.assertEqual(url, 'http://127.0.0.1:4321')
        self.assertEqual(written['SHA256SUMS'].decode(),
                         f'# paperboat-release {g33.FAKE_RELEASE}\n{digest}  pb-windows-amd64.exe\n')
        self.assertIn(b'BEGIN SSH SIGNATURE', written['SHA256SUMS.sig'])
        self.assertIn('Copy-Item', served[0])

    def test_the_mode_is_one_of_two(self):
        for value, want in (('', 'published'), ('published', 'published'), ('build', 'build'), ('main', None)):
            with mock.patch.dict(os.environ, {'E2E_G33_INSTALL': value}):
                if want:
                    self.assertEqual(g33.install_mode(), want)
                else:
                    self.assertRaises(V.SetupError, g33.install_mode)

    @unittest.skipUnless(sys.platform == 'linux' and shutil.which('curl') and shutil.which('ssh-keygen'),
                         'runs the installer with curl and ssh-keygen on Linux')
    def test_the_pointed_installer_installs_the_served_build_through_curl_pipe_sh(self):
        arch = {'x86_64': 'amd64', 'aarch64': 'arm64'}[os.uname().machine]
        with tempfile.TemporaryDirectory() as folder:
            folder = os.path.realpath(folder)
            release, home = Path(folder, 'release'), Path(folder, 'home')
            release.mkdir()
            home.mkdir()
            asset = release / f'pb-linux-{arch}'
            system = Path(folder, 'system')  # stands for /usr/local/bin, which only root writes
            asset.write_text('#!/bin/sh\ncase $1 in\n'
                             f'  install) mkdir -p {system} && cp "$0" {system}/pb && '
                             f'printf \'{{"ok":true,"data":{{"executable":"{system}/pb"}}}}\\n\' ;;\n'
                             '  *) echo served-build ;;\nesac\n')
            sums, signature, signers = g33.signed_release(g33.FAKE_RELEASE, asset.name, build.digest(asset))
            (release / 'SHA256SUMS').write_text(sums)
            (release / 'SHA256SUMS.sig').write_text(signature)
            (release / 'install.sh').write_text(g33.point_at(INSTALL_SH.read_text(), str(release), signers))

            def one_liner():
                return subprocess.run(['sh', '-c', f'curl -fsSL file://{release}/install.sh | sh -s -- --no-setup'],
                                      env={'HOME': str(home), 'PATH': os.environ['PATH']}, capture_output=True,
                                      text=True, timeout=120, stdin=subprocess.DEVNULL)
            done = one_liner()
            self.assertEqual((done.returncode, done.stdout.strip()), (0, 'served-build'), done.stderr[-1500:])
            self.assertTrue((system / 'pb').exists())
            asset.write_text(asset.read_text() + '# changed after signing\n')
            self.assertIn('digest mismatch', one_liner().stderr)


class WindowsUninstallParent(unittest.TestCase):
    """`pb uninstall` from inside the install root: the helper waits for that parent (g33, Windows)."""

    STATUS = r'C:\Users\x\AppData\Local\Temp\Paperboat Uninstall\0123456789abcdef0123456789abcdef\status.json'

    def test_the_batch_runs_uninstall_then_waits_for_the_release(self):
        batch = g33.uninstall_parent_batch(r'C:\Program Files\Paperboat\bin\pb.exe', r'C:\w\receipt.json',
                                           r'C:\w\rc.txt', r'C:\w\release')
        lines = batch.splitlines()
        self.assertIn(r'"C:\Program Files\Paperboat\bin\pb.exe" uninstall --confirmation "UNINSTALL PAPERBOAT" '
                      r'--hostname "%COMPUTERNAME%" --json > "C:\w\receipt.json" 2>&1', lines)
        # the exit code is read on the next line, so it is the uninstall's, and the wait follows it
        self.assertEqual(lines[2], r'echo %ERRORLEVEL%>"C:\w\rc.txt"')
        self.assertIn(r'if exist "C:\w\release" goto pbe2e-done', lines)
        self.assertEqual(lines[-1], ':pbe2e-done')

    def test_only_a_pending_receipt_with_a_helper_status_path_counts(self):
        good = json.dumps({'state': 'pending', 'completion_status_path': self.STATUS})
        self.assertEqual(g33.windows_uninstall_status_path(good), self.STATUS)
        wrapped = json.dumps({'data': {'state': 'pending', 'completion_status_path': self.STATUS}})
        self.assertEqual(g33.windows_uninstall_status_path(wrapped), self.STATUS)
        for receipt in ('', 'not json', '[]', json.dumps({'state': 'completed'}),
                        json.dumps({'state': 'pending'}),
                        json.dumps({'state': 'pending', 'completion_status_path': r'C:\elsewhere\status.json'}),
                        json.dumps({'state': 'pending', 'completion_status_path': self.STATUS.replace(
                            'Paperboat Uninstall', 'Paperboat Uninstall\\..\\x')})):
            self.assertIsNone(g33.windows_uninstall_status_path(receipt), receipt)

    def test_only_the_helpers_own_status_file_has_a_state(self):
        raw = json.dumps({'schema': 'paperboat.windows-uninstall-status/v1', 'state': 'waiting_for_parent'})
        self.assertEqual(g33.windows_uninstall_state(raw), 'waiting_for_parent')
        for bad in ('', '{}', json.dumps({'schema': 'other/v1', 'state': 'completed'}),
                    json.dumps({'schema': 'paperboat.windows-uninstall-status/v1', 'state': ''})):
            self.assertRaises(ValueError, g33.windows_uninstall_state, bad)

    def test_the_sabotage_switch_and_the_assert_are_registered(self):
        registered = g33.run.golden
        self.assertIn('uninstall-parent-outside-root', registered.breaks)
        self.assertTrue(any('inside the install root' in text for text in registered.asserts))

    class Device:
        """A strainer of the surfaces the step drives: the helper waits while the parent is held, unless the
        parent was launched from outside the root (outside=True), when it goes straight to removing."""

        def __init__(self, outside=False):
            self.outside, self.workdir = outside, r'C:\w'
            self.launched = self.released = False
            self.copied = ''

        def path(self, *parts):
            return '\\'.join(str(part).rstrip('\\') for part in parts)

        def sh(self, script, **_):
            if 'Win32_Process' in script:
                self.launched = True
                return base.Result(0, '0 4242\r\n', '')
            if 'Copy-Item' in script:
                self.copied = script
                return base.Result(0, '', '')
            if 'Get-Process -Id 4242' in script:
                return base.Result(0, '' if self.released else 'alive\r\n', '')
            if '[Environment]::SystemDirectory' in script:
                return base.Result(0, 'C:\\Windows\\System32\r\n', '')
            return base.Result(0, '', '')

        def write(self, path, data):
            if path.endswith('release'):
                self.released = True

        def exists(self, path):
            return not (self.released and path == g33.WINDOWS_PB_EXE)

        def read(self, path):
            if path.endswith('receipt.json'):
                return json.dumps({'state': 'pending', 'completion_status_path':
                                   WindowsUninstallParent.STATUS}).encode()
            if path.endswith('status.json'):
                state = 'completed' if self.released else \
                    ('removing' if self.outside else 'waiting_for_parent') if self.launched else 'scheduled'
                return json.dumps({'schema': 'paperboat.windows-uninstall-status/v1', 'state': state}).encode()
            return b'0\r\n'

        def leftovers(self):
            return [] if self.released else [r'state C:\Program Files\Paperboat']

    class T:
        def __init__(self, broken=False):
            self._broken, self.failed, self.notes, self.cleanups = broken, [], {}, []

        @contextlib.contextmanager
        def step(self, name, independent=False):
            try:
                yield
            except V.CheckFailed as problem:
                self.failed.append((name, str(problem)))
                raise

        def check(self, ok, why):
            if not ok:
                raise V.CheckFailed(why)

        def equal(self, got, want, what):
            self.check(got == want, f'{what}: got {got!r}, want {want!r}')

        def broken(self, name):
            return self._broken

        def note(self, key, value):
            self.notes[key] = value

        def cleanup(self, action, what):
            self.cleanups.append((what, action))

        def pause(self, seconds, why):
            self.notes['paused'] = seconds

        def wait_until(self, probe, timeout, what, interval=1.0, error=V.CheckFailed):
            for _ in range(500):
                try:
                    value = probe()
                    if value:
                        return value
                except AssertionError:
                    continue
            raise error(what)

        def redact(self, text):
            return text

    def run_step(self, outside):
        device, t = self.Device(outside), self.T(outside)
        openssh = types.SimpleNamespace(records=None, read_record=lambda: None)
        with mock.patch.object(g33.removal_logs, 'save', lambda *a, **k: None), \
                mock.patch.object(g33.uninstall, 'keep', lambda *a: None):
            try:
                g33.windows_uninstall_from_installed_parent(t, device, openssh)
            except V.CheckFailed:
                pass  # t.step already recorded it, as the real one does before re-raising
        return device, t

    def test_held_until_the_parent_exits_then_nothing_is_left(self):
        device, t = self.run_step(outside=False)
        self.assertEqual(t.failed, [])
        # the parent ran from a copy of cmd.exe inside the install root, and was released to finish
        self.assertIn(g33.PARENT_EXE, device.copied)
        self.assertTrue(device.released)
        self.assertEqual(t.notes['paused'], g33.PARENT_HOLD)
        self.assertEqual(t.notes['uninstall_parent_status'], self.STATUS)
        # the held parent is let out by a cleanup registered before it started, on every exit path
        self.assertEqual(len(t.cleanups), 1)

    def test_a_parent_outside_the_root_is_not_waited_for_and_the_step_fails(self):
        device, t = self.run_step(outside=True)
        self.assertEqual(device.copied, '')  # System32's cmd.exe, nothing copied into the root
        self.assertEqual(len(t.failed), 1)
        self.assertIn('not waiting_for_parent', t.failed[0][1])
        self.assertTrue(device.released)  # the finally let the parent out even though the step failed


if __name__ == '__main__':
    unittest.main()
