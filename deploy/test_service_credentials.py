import io
import json
import subprocess
import sys
import unittest
from pathlib import Path
from unittest.mock import patch

import service_credentials as launcher


class ServiceCredentialsTest(unittest.TestCase):
    def test_service_receives_only_its_fields_and_no_json_descriptor(self):
        data = {
            "nbco": {
                "qdrant": {"api_key": "vector-value"},
                "telegram": {"api_id": 42, "api_hash": "telegram-value"},
                "ai": {"api_key": "other-value"},
            }
        }
        for service, expected in [
            ("qdrant", {"QDRANT__SERVICE__API_KEY": "vector-value"}),
            ("telegram-bot-api", {"TELEGRAM_API_ID": "42", "TELEGRAM_API_HASH": "telegram-value"}),
        ]:
            with self.subTest(service=service), patch.object(sys, "argv", ["start", service, "--flag"]), \
                    patch.object(sys, "stdin", io.StringIO(json.dumps(data))), \
                    patch.dict(launcher.os.environ, {}, clear=True), \
                    patch.object(launcher.os, "dup2") as dup, patch.object(launcher.os, "execve") as run:
                launcher.main()
                self.assertEqual(dup.call_args.args[1], 0)
                command = f"/usr/local/bin/{service}"
                run.assert_called_once_with(command, [command, "--flag"], expected)

    def test_bad_input_fails_without_disclosing_values(self):
        for service, value in [
            ("qdrant", "bad-private-value"),
            ("qdrant", '{"nbco":{"qdrant":{"api_key":"private-value\\nline"}}}'),
            ("telegram-bot-api", '{"nbco":{"telegram":{"api_id":"private-value"}}}'),
            ("other", "{}"),
        ]:
            result = subprocess.run(
                [sys.executable, "-I", str(Path(launcher.__file__)), service],
                input=value, capture_output=True, text=True,
            )
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("credentials", result.stderr)
            self.assertNotIn("private-value", result.stdout + result.stderr)
