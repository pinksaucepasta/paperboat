"""Only plain https addresses and a bare host name may go into a published build."""
import contextlib
import io
import unittest

import validate_endpoints as v

GOOD = {"SERVER_URL": "https://API.example.test/", "RELEASE_URL": "https://get.example.test/tuf",
        "RELEASE_HOST": "origin.example.test", "LOCAL_ACCESS_DOMAIN": "private.example.test", "SSH_ENDINGS": "pb.test,a.test"}


def run(names, **change):
    out = io.StringIO()
    with contextlib.redirect_stdout(out), contextlib.redirect_stderr(io.StringIO()):
        status = v.main(names, GOOD | change)
    return status, out.getvalue()


class ValidateEndpointsTest(unittest.TestCase):
    def test_outputs_are_normalised(self):
        self.assertEqual(run(list(v.CHECKS)), (0, "server_url=https://api.example.test\n"
                                                  "release_url=https://get.example.test/tuf\n"
                                                  "release_base_url=https://get.example.test\n"
                                                  "release_host=origin.example.test\n"
                                                  "local_access_domain=private.example.test\n"
                                                  "ssh_endings=pb.test,a.test\n"))

    def test_refusals(self):
        shared = ["", "http://a.test", "https://u@a.test", "https://u:p@a.test", "https://a.test?q=1", "https://a.test#f",
                  "https://a.test:8443", "https://a.test:x", " https://a.test", "https://a.test ", "https://a .test"]
        cases = [("server", "SERVER_URL", shared + ["https://a.test/path"]),
                 ("release", "RELEASE_URL", [s and s + "/tuf" for s in shared[:5]] + ["https://a.test", "https://a.test/tuf/"]),
                 ("host", "RELEASE_HOST", ["", "a b", " a", "a/b", "a:22"]),
                 ("local-domain", "LOCAL_ACCESS_DOMAIN", ["", "single", "A.test"]),
                 ("ssh-endings", "SSH_ENDINGS", ["", "a,,b", "A"])]
        for name, variable, values in cases:
            for value in values:
                with self.subTest(variable=variable, value=value):
                    self.assertEqual(run([name], **{variable: value}), (1, ""))

    def test_unknown_name(self):
        self.assertEqual(run(["nonsense"]), (64, ""))


if __name__ == "__main__":
    unittest.main()
