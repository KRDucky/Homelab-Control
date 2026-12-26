# SPDX-FileCopyrightText: 2026 The Homelab Control Authors
#
# SPDX-License-Identifier: GPL-3.0-or-later

"""scripts/graphify_review.py: the Graphify impact logic used for the review that
docs/project/08-TESTING-AND-ACCEPTANCE.md requires. Standard library only."""

import contextlib
import importlib.util
import json
import os
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest import mock

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))


def load(path, name):
    spec = importlib.util.spec_from_file_location(name, os.path.join(ROOT, path))
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


review = load("scripts/graphify_review.py", "graphify_review")


def git(*args):
    return subprocess.run(["git", "-c", "core.hooksPath=/dev/null", "-c", "commit.gpgsign=false",
                           "-c", "user.name=Fixture", "-c", "user.email=test@example.invalid", *args],
                          check=True, capture_output=True, text=True).stdout.strip()


class Impact(unittest.TestCase):
    @mock.patch.dict(os.environ, {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}, clear=True)
    def test_tracked_compat_source_reaches_diff_and_archive(self):
        path = Path("compat/reader.go")

        def extract(src, out, commit):
            self.assertTrue((src / path).is_file())
            return [{"id": "reader", "source_file": str(path)}], [], {"nodes": 1, "edges": 0, "files": 1}, "fixture"

        with tempfile.TemporaryDirectory(dir=".") as tmp, contextlib.chdir(tmp):
            git("init", "-q")
            Path("README").touch()
            git("add", "-f", "README")
            git("commit", "-qm", "base")
            path.parent.mkdir()
            path.write_text("package fixture\nfunc Read() {}\n", encoding="utf-8")
            git("add", "-f", str(path))
            git("commit", "-qm", "reader")
            with mock.patch.object(review, "build_graph", extract):
                self.assertEqual(review.main(["--base", "HEAD^", "--out", "report"]), 0)
            report = json.loads(Path("report/impact.json").read_text(encoding="utf-8"))
            self.assertEqual([f["path"] for f in report["files"]], [str(path)])

    @mock.patch.dict(os.environ, {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}, clear=True)
    def test_two_parent_merge_reports_head_relative_to_exact_base(self):
        with tempfile.TemporaryDirectory(dir=".") as tmp, contextlib.chdir(tmp):
            git("init", "-q")

            def tree_with(*paths):
                git("read-tree", "--empty")
                for path in paths:
                    Path(path).touch()
                git("add", "-f", "README", *paths)
                return git("write-tree")

            Path("README").touch()
            root = git("commit-tree", tree_with(), "-m", "root")
            base = git("commit-tree", tree_with("base"), "-p", root, "-m", "base")
            feature = git("commit-tree", tree_with("feature"), "-p", root, "-m", "feature")
            other = git("commit-tree", tree_with("other"), "-p", root, "-m", "other")
            merge = git("commit-tree", tree_with("base", "feature"), "-p", base, "-p", feature, "-m", "merge")
            multi = git("commit-tree", tree_with("base", "feature", "other"),
                        "-p", base, "-p", feature, "-p", other, "-m", "multi")
            graph = ([], [], {"nodes": 0, "edges": 0, "files": 0}, "fixture")
            for commit, ref, expected_base, expected_head, changes in [
                (merge, "HEAD^1", base, feature, [("A", "feature")]),
                (merge, "HEAD^2", feature, base, [("A", "base")]),
                (merge, root, root, base, [("A", "base"), ("A", "feature")]),
                (merge, other, other, base, [("A", "base"), ("A", "feature"), ("D", "other")]),
                (multi, "HEAD^1", base, base, [("A", "feature"), ("A", "other")]),
                (multi, "HEAD^2", feature, base, [("A", "base"), ("A", "other")]),
                (feature, "HEAD^", root, feature, [("A", "feature")]),
            ]:
                with self.subTest(commit=commit, ref=ref), mock.patch.object(review, "build_graph", return_value=graph):
                    git("update-ref", "HEAD", commit)
                    git("read-tree", "--reset", "-u", commit)
                    tree = git("rev-parse", "HEAD^{tree}")
                    self.assertEqual(review.main(["--base", ref, "--expect", commit, "--out", "report"]), 0)
                    report = json.loads(Path("report/impact.json").read_text(encoding="utf-8"))
                    self.assertEqual((report["indexedCommit"], report["indexedTree"]), (commit, tree))
                    self.assertEqual((report["headCommit"], report["baseCommit"]), (expected_head, expected_base))
                    self.assertEqual([(f["status"], f["path"]) for f in report["files"]], changes)
                    markdown = Path("report/IMPACT.md").read_text(encoding="utf-8")
                    self.assertIn(f"Indexed commit: `{commit}` (tree `{tree}`)", markdown)
                    self.assertIn(f"Head commit: `{expected_head}`; base: `{expected_base}`", markdown)

    NODES = [
        {"id": "a_run", "label": "Run", "source_file": "backend/a/a.go"},
        {"id": "a_test", "label": "TestRun", "source_file": "backend/a/a_test.go"},
        {"id": "b_use", "label": "Use", "source_file": "backend/b/b.go"},
        {"id": "c_lib", "label": "Lib", "source_file": "backend/c/c.go"},
        {"id": "ui", "label": "Page", "source_file": "frontend/app/src/Page.tsx"},
    ]
    LINKS = [
        {"source": "a_test", "target": "a_run", "relation": "calls"},
        {"source": "b_use", "target": "a_run", "relation": "calls"},
        {"source": "a_run", "target": "c_lib", "relation": "imports_from"},
    ]

    def test_dependents_dependencies_and_tests(self):
        r = review.impact(self.NODES, self.LINKS, [("M", "backend/a/a.go")])
        self.assertEqual(r["status"], "complete")
        f = r["files"][0]
        self.assertEqual(f["nodes"], 1)
        self.assertEqual([d["path"] for d in f["dependents"]], ["backend/a/a_test.go", "backend/b/b.go"])
        self.assertEqual(f["dependencies"], [{"path": "backend/c/c.go", "relations": ["imports_from"]}])
        self.assertEqual(f["tests"], ["backend/a/a_test.go"])
        self.assertEqual(f["testsChanged"], [])

    def test_changed_source_without_node_is_incomplete(self):
        r = review.impact(self.NODES, self.LINKS, [("M", "backend/a/a.go"), ("A", "backend/d/new.go")])
        self.assertEqual(r["status"], "incomplete")
        self.assertEqual(r["gaps"], ["backend/d/new.go"])

    def test_unparsed_types_and_deletions_are_listed_not_gaps(self):
        r = review.impact(self.NODES, self.LINKS, [("M", "docs/x.md"), ("M", "ci/run.sh"), ("D", "backend/old.go")])
        self.assertEqual(r["status"], "not-applicable")
        self.assertEqual(r["gaps"], [])
        self.assertEqual(r["unindexed"], ["docs/x.md", "ci/run.sh"])
        self.assertIn("deleted", r["files"][2]["note"])

    def test_markdown_names_the_commit_and_gaps(self):
        r = review.impact(self.NODES, self.LINKS, [("A", "backend/d/new.go")])
        r.update(indexedCommit="c" * 40, indexedTree="t" * 40, headCommit="h" * 40, baseCommit="b" * 40,
                 graphifyVersion="0.0", graph={"nodes": 5, "edges": 3, "files": 5})
        md = review.markdown(r)
        self.assertIn("`" + "c" * 40 + "`", md)
        self.assertIn("review incomplete", md)
        self.assertIn("`backend/d/new.go`", md)

    def test_tests_that_name_a_changed_file(self):
        with tempfile.TemporaryDirectory() as tmp:
            src = review.Path(tmp)
            (src / "tests").mkdir()
            (src / "tests/test_tool.py").write_text("load('ci/tool.py')\n", encoding="utf-8")
            (src / "ci").mkdir()
            (src / "ci/tool.py").write_text("x = 1  # not a test, so not counted: ci/other.sh\n", encoding="utf-8")
            changed = [("M", "ci/tool.py"), ("M", "ci/other.sh"), ("D", "ci/gone.py")]
            mentions = review.test_mentions(src, changed)
        self.assertEqual(mentions, {"ci/tool.py": ["tests/test_tool.py"]})
        r = review.impact(self.NODES, self.LINKS, changed, mentions)
        self.assertEqual(r["files"][0]["testsNaming"], ["tests/test_tool.py"])
        self.assertEqual(r["files"][1]["testsNaming"], [])

    def test_test_file_pattern(self):
        for path in ("backend/x/y_test.go", "frontend/app/src/a.test.tsx", "tests/release/test_x.py", "tests/e2e/run.sh"):
            self.assertRegex(path, review.TEST_FILE)
        for path in ("backend/x/y.go", "frontend/app/src/testing.ts"):
            self.assertNotRegex(path, review.TEST_FILE)


if __name__ == "__main__":
    unittest.main()
