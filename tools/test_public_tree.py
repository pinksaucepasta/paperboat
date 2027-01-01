"""Tests for public_tree.py on a small repository."""
import hashlib, pathlib, subprocess, sys, tempfile, unittest

sys.path.insert(0, str(pathlib.Path(__file__).parent))
import public_tree

TOOL = pathlib.Path(public_tree.__file__)


class PublicTree(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.dir = pathlib.Path(tmp.name)
        self.src, self.out = self.dir / "src", self.dir / "out"
        files = {
            "shared/go.mod": "module github.com/oldorg/boat/shared\n\nreplace x => github.com/oldorg/fork v1\n",
            "cli/a.go": 'package a\n\nimport (\n\t"github.com/nn/x"\n\t"github.com/oldorg/boat/shared/y"\n)\n\nvar _, _ = x.A, y.B\n',
            "install.sh": "repo=oldorg/boat\nother=oldorg/boat-tunnel\n",
            "PLAN.md": "notes", "tools/device-smoke/results/r.md": "notes", "hosts_test.txt": "ssh devbox devbox2 devbox-parser\n", "bun.lock": "plugin-devbox\n",
            "cli/internal/machineguard/a.go": 'package g\n\nimport _ "github.com/oldorg/boat/shared"\n',
            "cli/internal/machineguard/revision.go": 'package g\n\nconst RevisionSourceSHA256 = "00"\n',
        }
        for name, text in files.items():
            (self.src / name).parent.mkdir(parents=True, exist_ok=True)
            (self.src / name).write_text(text)
        self.git("init", "-q")
        self.git("add", ".")
        self.git("commit", "-qm", "private history")

    def git(self, *args, at=None):
        return subprocess.run(["git", "-c", "user.name=Real Person", "-c", "user.email=me@private.test", *args],
                              cwd=at or self.src, check=True, capture_output=True, text=True).stdout

    def run_tool(self, *extra):
        return subprocess.run([sys.executable, TOOL, "HEAD", self.out, "ab/boat", *extra], cwd=self.src, capture_output=True, text=True)

    def test_renames_leaves_notes_out_and_has_one_anonymous_commit(self):
        (self.dir / "words").write_text("devbox linux1\ndevbox-parser devbox-parser\n")
        r = self.run_tool("--replace", self.dir / "words")
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertEqual((self.out / "shared/go.mod").read_text(),
                         "module github.com/ab/boat/shared\n\nreplace x => github.com/oldorg/fork v1\n")
        self.assertIn('\t"github.com/ab/boat/shared/y"\n\t"github.com/nn/x"\n', (self.out / "cli/a.go").read_text())
        self.assertEqual((self.out / "install.sh").read_text(), "repo=ab/boat\nother=oldorg/boat-tunnel\n")
        self.assertEqual((self.out / "hosts_test.txt").read_text(), "ssh linux1 devbox2 devbox-parser\n")
        self.assertEqual((self.out / "bun.lock").read_text(), "plugin-devbox\n")
        guard = self.out / "cli/internal/machineguard"
        want = hashlib.sha256(b"a.go\n" + (guard / "a.go").read_bytes()).hexdigest()
        self.assertIn(want, (guard / "revision.go").read_text())
        self.assertFalse((self.out / "PLAN.md").exists() or (self.out / "tools/device-smoke/results").exists())
        self.assertEqual(self.git("log", "--format=%an %ae %s", at=self.out), "ab ab@users.noreply.github.com Paperboat\n")
        self.assertEqual(self.git("status", "--porcelain", at=self.out), "")

    def test_a_refused_line_fails_with_its_place(self):
        (self.dir / "refuse").write_text("devbox2\n")
        r = self.run_tool("--refuse", self.dir / "refuse")
        self.assertEqual((r.returncode, r.stdout), (1, "hosts_test.txt:1: devbox2\n"))

    def test_a_protobuf_descriptor_keeps_its_lengths_right(self):
        path = b"github.com/oldorg/boat/cli/internal/proto;proto"
        data = b"ResponseB%cZ%c%sb\x06proto3" % (len(path) + 2, len(path), path)
        want = path.replace(b"oldorg", b"ab")
        self.assertEqual(public_tree.rename(data, b"oldorg/boat", b"ab/boat"),
                         b"ResponseB%cZ%c%sb\x06proto3" % (len(want) + 2, len(want), want))


if __name__ == "__main__":
    unittest.main()
