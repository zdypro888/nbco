import os
from pathlib import Path
import pwd
import socket
import subprocess
import sys
import tempfile
from types import SimpleNamespace
import unittest

from codex import render


def account(uid=4217, user="assistant-runner", home="/home/ops/assistant"):
    return SimpleNamespace(pw_uid=uid, pw_name=user, pw_dir=home)


class CodexServiceTest(unittest.TestCase):
    def test_unit_and_socket_use_the_same_account(self):
        files = render.render(account(), "/opt/ai/bin")
        unit = files["nbco-codex.service"]
        self.assertIn("\nUser=assistant-runner\n", unit)
        self.assertIn("HOME=/home/ops/assistant CODEX_HOME=/home/ops/assistant/.codex", unit)
        self.assertIn("BindReadOnlyPaths=/etc/nbco-codex.toml:/home/ops/assistant/.codex/config.toml", unit)
        self.assertIn("BindPaths=/run/nbco-codex:/tmp/codex-daemon-4217", unit)
        self.assertIn("RuntimeDirectoryMode=0700", unit)
        self.assertIn("ExecStart=/opt/ai/bin/codex app-server", unit)
        for content in files.values():
            self.assertIn("/tmp/codex-daemon-4217", content)
            self.assertNotIn("/root", content)
            self.assertNotRegex(content, r"@[A-Z_]+@")

    def test_no_unit_interpolation(self):
        for path in ("/", "relative", "/home/%u", "/a\nUser=x", "/a:b", "/a/../b", "/a b"):
            with self.subTest(path=path), self.assertRaises(ValueError):
                render.render(account(home=path))
            with self.subTest(libexec=path), self.assertRaises(ValueError):
                render.render(account(), path)
        with self.assertRaises(ValueError):
            render.render(account(user="x\nUser=other"))

    def test_private_socket_discovery(self):
        # Model the private mount in a temporary tree. Never follow the
        # symlink into the host's /tmp namespace.
        with tempfile.TemporaryDirectory(dir="/tmp") as root, socket.socket(socket.AF_UNIX) as sock:
            directory = Path(root)
            helper = directory / "discover"
            helper.write_text(render.render(account())["discover.sh"].replace("/run/nbco-codex", root))
            path = directory / "server.sock"
            inner = directory / "f09a"
            sock.bind(str(inner))

            def discover(*args):
                return subprocess.run(["sh", str(helper), *args], text=True, capture_output=True)

            command = ("app-server", "daemon", "start")
            for target in ("/tmp/codex-daemon-0/f09a", "/tmp/codex-daemon-4217/../f09a",
                           "/tmp/codex-daemon-4217/link", str(inner)):
                path.symlink_to(target)
                self.assertNotEqual(discover(*command).returncode, 0)
                path.unlink()
            path.symlink_to("/tmp/codex-daemon-4217/f09a")
            self.assertEqual(discover(*command).stdout, '{"socketPath":"' + str(inner) + '"}\n')
            self.assertNotEqual(discover("login").returncode, 0)
            path.unlink()
            inner.rename(path)
            self.assertEqual(discover(*command).stdout, '{"socketPath":"' + str(path) + '"}\n')
            path.rename(directory / "other")
            inner.symlink_to(directory / "other")
            path.symlink_to("/tmp/codex-daemon-4217/f09a")
            self.assertNotEqual(discover(*command).returncode, 0)

    def test_cli_never_overwrites_existing_files(self):
        with tempfile.TemporaryDirectory() as root:
            owner = pwd.getpwuid(os.geteuid())
            cmd = [sys.executable, render.__file__, "--user", owner.pw_name, "--out", root]
            subprocess.run(cmd, check=True)
            for name, content in render.render(owner).items():
                self.assertEqual((Path(root) / name).read_text(), content)
            p = subprocess.run(cmd, capture_output=True)
            self.assertNotEqual(p.returncode, 0)
