"""Synthetic regression tests for privacy checks. Never print rejected input."""
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

from check_privacy import identity, scan

SCRIPT = Path(__file__).with_name("check_privacy.py").resolve()
SAFE = "sample@users.noreply.github.com"
BAD = "sample" + "@" + "example.invalid"


class PrivacyTest(unittest.TestCase):
    def test_patterns(self):
        for value in [BAD, "138" + "00000000", "110101" + "19900101" + "001X",
                      "sample(" + "测试" + ")", "姓名：" + "测试", "/Users" + "/sample/project"]:
            with self.assertRaises(SystemExit) as err:
                scan(value.encode(), "synthetic")
            self.assertNotIn(value, str(err.exception))
        scan(("Co-authored-by: sample <" + SAFE + ">").encode(), "safe")
        scan("runbook（确定性）".encode(), "safe")
        with self.assertRaises(SystemExit):
            scan(b"private example", "test", ["private example"])

    def test_identity(self):
        identity(b"sample", SAFE.encode(), "safe")
        identity(b"GitHub", b"noreply@github.com", "safe")
        identity(b"dependabot[bot]", b"123+dependabot[bot]@users.noreply.github.com", "safe")
        for name, email in [(b"sample", BAD.encode()), (b"Full Name", SAFE.encode())]:
            with self.assertRaises(SystemExit):
                identity(name, email, "test")

    def test_history_and_index(self):
        with tempfile.TemporaryDirectory() as tmp:
            # Do not inherit the parent hook's index or object database.
            env = {k: v for k, v in os.environ.items() if not k.startswith(("GIT_", "GITHUB_", "OPSAGENT_"))}
            env.update(GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM="1",
                       GIT_AUTHOR_NAME="sample", GIT_COMMITTER_NAME="sample",
                       GIT_AUTHOR_EMAIL=SAFE, GIT_COMMITTER_EMAIL=SAFE)

            def git(*args):
                return subprocess.check_output(["git", *args], cwd=tmp, env=env).decode().strip()

            def check(*args, stdin="", ok=False):
                r = subprocess.run([sys.executable, SCRIPT, *args], cwd=tmp, env=env,
                                   text=True, capture_output=True, input=stdin)
                self.assertEqual(r.returncode, 0 if ok else 1)
                self.assertIn("GREEN" if ok else "[email]", r.stdout + r.stderr)
                self.assertNotIn(BAD, r.stdout + r.stderr)

            git("init", "-q")
            git("commit", "--allow-empty", "-qm", "base")
            base = git("rev-parse", "HEAD")
            git("update-ref", "refs/remotes/origin/main", base)
            check(ok=True)
            f = Path(tmp) / "sample"
            f.write_text(BAD)
            git("add", "sample")
            f.write_text("clean")
            check("--commit-msg", str(f))
            git("commit", "-qm", "temporary")
            git("commit", "-qam", "cleanup")
            check()
            check("--pre-push", stdin=f"refs/heads/test {git('rev-parse', 'HEAD')} refs/heads/test {base}\n")


if __name__ == "__main__":
    unittest.main()
