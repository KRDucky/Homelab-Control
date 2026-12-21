"""The broker (ops.AuthRefused*) and hc-api (auth.Reason*) spell the shared
auth.verify refusal reasons the same way. hc-api cannot import the broker, so
nothing else ties them together: a rename would quietly turn the expired hint
into a wrong-password answer (ADR 0018)."""
from pathlib import Path
import re
import unittest

ROOT = Path(__file__).resolve().parents[2]
API = ROOT / "backend/internal/auth/users.go"
BROKER = ROOT / "backend/internal/broker/ops/authverify.go"


def consts(path, prefix):
    return dict(re.findall(r"\b" + prefix + r'([A-Za-z]+)\s*=\s*"([^"]+)"', path.read_text()))


class AuthReasons(unittest.TestCase):
    def test_shared_reasons_match(self):
        api = consts(API, "Reason")
        broker = consts(BROKER, "AuthRefused")
        for name in ("Expired", "Limited"):
            self.assertIn(name, api, name)
            self.assertIn(name, broker, name)
            self.assertEqual(api[name], broker[name], name)


if __name__ == "__main__":
    unittest.main()
