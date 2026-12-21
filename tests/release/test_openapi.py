# SPDX-FileCopyrightText: 2026 The Homelab Control Authors
#
# SPDX-License-Identifier: GPL-3.0-or-later

"""Check the parsed contract alongside the Go route and scope guard."""

import os
from pathlib import Path
import unittest

try:
    import yaml  # Already used by test_workflow_policy in CI.
except ImportError:
    yaml = None

SPEC = Path(__file__).resolve().parents[2] / "schemas/openapi/homelab-control.v1.yaml"
PUBLIC = {"GET /health", "POST /auth/login", "GET /auth/oidc", "GET /auth/oidc/start", "GET /auth/oidc/callback"}
# Other authenticated reads require a token via handleCSRFRead, auditedGET
# or a handler-specific check. Review new exceptions against the handler.
SESSION_READS = {
    "/auth/session", "/auth/sessions", "/audit", "/host/overview", "/host/settings",
    "/capabilities", "/services", "/services/timers", "/services/sockets",
    "/services/units/{unit}", "/operations", "/hardware",
}


@unittest.skipIf(yaml is None and not os.environ.get("GITHUB_ACTIONS"), "PyYAML not installed")
class OpenAPI(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        if yaml is None:
            raise AssertionError("PyYAML is required in CI")
        cls.doc = yaml.safe_load(SPEC.read_text(encoding="utf-8"))

    def test_operation_security(self):
        for path, item in self.doc["paths"].items():
            for method, op in item.items():
                if method == "parameters":
                    continue
                route = f"{method.upper()} {path}"
                with self.subTest(route=route):
                    schemes = {"session": []}
                    if method != "get" or path not in SESSION_READS:
                        schemes["csrf"] = []
                    # A single requirement object means AND; separate objects mean OR.
                    self.assertEqual(op.get("security"), [] if route in PUBLIC else [schemes])

    def test_origin_header(self):
        origin = self.doc["components"]["parameters"]["Origin"]
        self.assertEqual((origin["name"], origin["in"], origin["required"]), ("Origin", "header", True))
        ref = {"$ref": "#/components/parameters/Origin"}
        for path, item in self.doc["paths"].items():
            for method, op in item.items():
                if method != "parameters":
                    with self.subTest(path=path, method=method):
                        self.assertEqual(op.get("parameters", []).count(ref), int(method != "get"))

    def test_description_fields(self):
        # In a YAML flow mapping, unquoted commas turn prose into
        # additional keys with empty values, truncating the description.
        def check(obj):
            if isinstance(obj, list):
                for child in obj:
                    check(child)
            elif isinstance(obj, dict):
                if isinstance(obj.get("description"), str):
                    self.assertNotIn(None, obj.values(), obj)
                for child in obj.values():
                    check(child)

        check(self.doc)
