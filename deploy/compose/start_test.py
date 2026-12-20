"""Disposable installer tests. No containers, downloads or real credentials."""
import base64
from contextlib import redirect_stdout
import fcntl
import io
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

import start

HERE = Path(__file__).resolve().parent


class FirstStart(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.addCleanup(os.chdir, Path.cwd())
        os.chdir(temp.name)
        self.stack = Path.cwd()
        (self.stack / "media").mkdir()
        self.cfg = (f"VELVET_MEDIA_PATH={self.stack}/media\nVELVET_DATA_PATH={self.stack}/data\n"
                    "VELVET_PUBLIC_URL=https://example.invalid\n")
        self.env = self.stack / ".env"
        self.env.write_text(self.cfg)
        for mock in (patch.dict(os.environ, {"PATH": os.environ["PATH"], "HOME": temp.name}, clear=True),
                     patch.object(sys, "argv", ["start.py"]),
                     patch.object(start, "__file__", str(self.stack / "start.py")),
                     patch.object(sys.stdin, "isatty", return_value=True)):
            mock.start()
            self.addCleanup(mock.stop)

    def test_private_one_time_setup_and_failed_pull_retry(self):
        password = "spaces # $HOME ' \" `echo` and \\"
        self.env.write_text(self.cfg + "# Custom\nVELVET_DEVICE_TOKEN_SECRET=" + "a" * 64)
        out = io.StringIO()
        with patch("getpass.getpass", side_effect=[password, password]) as prompt, \
                patch("subprocess.run", side_effect=[None, subprocess.CalledProcessError(1, "up")]), \
                redirect_stdout(out), self.assertRaises(subprocess.CalledProcessError):
            start.main()
        self.assertEqual(prompt.call_count, 2)
        self.assertEqual(self.env.stat().st_mode & 0o777, 0o600)
        before = self.env.read_bytes()
        self.assertIn(b"# Custom\n", before)
        values, _ = start.settings(self.env.read_text().splitlines())
        self.assertEqual(values[start.USERNAME], "admin")
        self.assertEqual(values["VELVET_DEVICE_TOKEN_SECRET"], "a" * 64)
        keys = start.REQUIRED | start.OPTIONAL
        self.assertEqual(len({values[key] for key in keys}), 10)
        self.assertNotIn(password, out.getvalue())
        for name in keys:
            self.assertNotIn(values[name], out.getvalue())
            if name.endswith("_KEY"):
                self.assertEqual(len(base64.b64decode(values[name], validate=True)), 32)
        with patch("getpass.getpass", side_effect=AssertionError("prompted again")), patch("subprocess.run") as run:
            start.main()
            self.assertEqual(run.call_args.args[0][-3:], ["up", "-d", "--wait"])
        self.assertEqual(before, self.env.read_bytes())

    def test_password_failure_leaves_file_untouched(self):
        for entries in (["short"], ["a long password", "not the same"], [KeyboardInterrupt()]):
            with patch("getpass.getpass", side_effect=entries), self.assertRaises((SystemExit, KeyboardInterrupt)):
                start.prepare(False)
            self.assertEqual(self.env.read_text(), self.cfg)

    def test_oidc_only_stays_oidc_only(self):
        self.env.write_text(self.cfg + "VELVET_ADMIN_USERNAME=\nVELVET_ADMIN_PASSWORD=\n"
                            + "".join(key + "=example\n" for key in start.OIDC))
        with patch("getpass.getpass", side_effect=AssertionError("unexpected local admin")):
            start.prepare(False)
            start.prepare(False)
        values, _ = start.settings(self.env.read_text().splitlines())
        self.assertNotIn(start.USERNAME, values)
        self.assertNotIn(start.PASSWORD, values)
        self.assertTrue(start.REQUIRED.issubset(values))

    def test_existing_data_never_rekeys_and_preserves_disabled_features(self):
        Path("data").mkdir()
        Path("data/postgres").mkdir()
        with self.assertRaisesRegex(SystemExit, "Restore"):
            start.prepare(False)
        self.assertEqual(self.env.read_text(), self.cfg)
        legacy = self.cfg + "VELVET_ADMIN_USERNAME=owner\nVELVET_ADMIN_PASSWORD=already-configured\n"
        legacy += "".join(f"{k}={start.generate(k)}\n" for k in start.REQUIRED)
        self.env.write_text(legacy)
        start.prepare(False)
        self.assertEqual(self.env.read_text(), legacy)

    def test_rejects_removed_keys_even_before_data_exists(self):
        self.env.write_text(self.cfg + "VELVET_ADMIN_PASSWORD=unattended-password")
        start.prepare(False)
        damaged = self.env.read_text().replace("VELVET_BACKUP_ENCRYPTION_KEY=", "LOST=")
        self.env.write_text(damaged)
        with self.assertRaisesRegex(SystemExit, "Restore"):
            start.prepare(False)
        self.assertEqual(self.env.read_text(), damaged)

    def test_concurrent_setup_and_shell_overrides_fail_closed(self):
        fd = os.open(".", os.O_RDONLY)
        try:
            fcntl.flock(fd, fcntl.LOCK_EX)
            with self.assertRaisesRegex(SystemExit, "Another Velvet setup"):
                start.main()
        finally:
            os.close(fd)
        with patch.dict(os.environ, {"VELVET_POSTGRES_PASSWORD": "override"}), self.assertRaisesRegex(SystemExit, "Unset"):
            start.prepare(False)
        self.assertEqual(self.env.read_text(), self.cfg)

    def test_preflight_does_not_execute_password(self):
        for file in ("compose.yaml", "preflight.sh"):
            shutil.copy(HERE / file, file)
        with patch("getpass.getpass", return_value='$(touch executed) `touch also-executed` # $HOME'):
            start.prepare(False)
        Path("docker").write_text('#!/bin/sh\ntest "$1" = compose\n')
        Path("docker").chmod(0o700)
        result = subprocess.run(["sh", "preflight.sh"], capture_output=True,
                                env={"PATH": str(self.stack) + ":" + os.environ["PATH"]})
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse(Path("executed").exists() or Path("also-executed").exists())


if __name__ == "__main__":
    unittest.main()
