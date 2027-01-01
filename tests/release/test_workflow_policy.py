# SPDX-FileCopyrightText: 2026 The Homelab Control Authors
#
# SPDX-License-Identifier: GPL-3.0-or-later

"""Static policy checks for the release workflows (ADR 0009 Phase 1, docs/release/RELEASING.md).

The release workflow must be manual-only, least-privilege, draft-only and unable to publish, delete
or tag; the reusable build workflow must be read-only. Needs PyYAML (installed with spdx-tools in
CI); outside CI the tests are skipped when it is missing.
"""
import os
import re
import subprocess
import unittest
from pathlib import Path

try:
    import yaml
except ImportError:  # pragma: no cover
    yaml = None

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
WF = os.path.join(ROOT, ".github", "workflows")
SHA_USE = re.compile(r"^([\w.-]+/[\w.-]+)@([0-9a-f]{40})$")


def load(name):
    with open(os.path.join(WF, name), encoding="utf-8") as f:
        text = f.read()
    return text, yaml.safe_load(text)


def triggers(doc):
    return doc.get("on", doc.get(True))  # YAML 1.1 reads the key `on` as boolean True


def steps(doc):
    for jname, job in doc["jobs"].items():
        for st in job.get("steps", []):
            yield jname, st


def ci_pins():
    _, ci = load("ci.yml")
    pins = {}
    for _, st in steps(ci):
        m = SHA_USE.match(st.get("uses", ""))
        if m:
            pins.setdefault(m.group(1), set()).add(m.group(2))
    return pins


@unittest.skipIf(yaml is None and not os.environ.get("GITHUB_ACTIONS"), "PyYAML not installed")
class ReleaseWorkflowPolicy(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        if yaml is None:
            raise AssertionError("PyYAML is required in CI")
        cls.text, cls.rel = load("release.yml")
        cls.btext, cls.build = load("release-build.yml")
        cls.ctext, cls.ci = load("ci.yml")

    def test_manual_trigger_only(self):
        on = triggers(self.rel)
        self.assertEqual(set(on), {"workflow_dispatch"}, "release.yml must not run on push, tags, PRs or schedules")
        inputs = on["workflow_dispatch"]["inputs"]
        self.assertEqual(set(inputs), {"version"})
        self.assertTrue(inputs["version"]["required"])
        self.assertEqual(set(triggers(self.build)), {"workflow_call"}, "release-build.yml is reusable only")

    def test_least_privilege(self):
        self.assertEqual(self.rel["permissions"], {"contents": "read"})
        self.assertEqual(self.build["permissions"], {"contents": "read"})
        self.assertEqual(self.ci["permissions"], {"contents": "read"})
        writers = {j for j, job in self.rel["jobs"].items()
                   if any(v == "write" for v in (job.get("permissions") or {}).values())}
        self.assertEqual(writers, {"draft"}, "only the draft job may have write permission")
        self.assertEqual(self.rel["jobs"]["draft"]["permissions"], {"contents": "write"})
        for doc in (self.rel, self.build, self.ci):
            for j, job in doc["jobs"].items():
                perms = job.get("permissions") or {}
                for k in ("id-token", "attestations", "packages", "actions", "pull-requests", "issues"):
                    if k == "actions" and j == "preflight" and perms.get(k) == "read":
                        continue
                    self.assertNotIn(k, perms, f"{j}: unexpected permission {k}")
        for doc in (self.build, self.ci):
            for j, job in doc["jobs"].items():
                self.assertNotIn("write", (job.get("permissions") or {}).values(), j)

    def test_no_secrets_or_signing(self):
        for text in (self.text, self.btext):
            self.assertNotRegex(text, r"secrets\.(?!GITHUB_TOKEN)", "no secrets other than GITHUB_TOKEN")
            for word in ("gpg", "cosign", "attest-build-provenance", "id-token: write", "rpmsign", "signing_key"):
                self.assertNotIn(word, text.lower())

    def test_sequence_and_serialisation(self):
        jobs = self.rel["jobs"]
        self.assertEqual(self.rel["concurrency"]["cancel-in-progress"], False)
        self.assertEqual(jobs["preflight"]["if"], "github.ref == 'refs/heads/main'")
        self.assertEqual(set(jobs["gate"]["needs"] if isinstance(jobs["gate"]["needs"], list) else [jobs["gate"]["needs"]]), {"preflight"})
        self.assertEqual(set(jobs["build"]["needs"]), {"preflight", "gate"})
        self.assertEqual(jobs["build"]["uses"], "./.github/workflows/release-build.yml")
        self.assertEqual(jobs["build"]["with"]["mode"], "release")
        self.assertEqual(set(jobs["draft"]["needs"]), {"preflight", "build"})
        self.assertEqual(jobs["draft"]["environment"], "release")
        dry = self.ci["jobs"]["release-dry-run"]
        self.assertEqual(dry["uses"], "./.github/workflows/release-build.yml")
        self.assertEqual(dry["with"]["mode"], "dry-run")

    def test_draft_only_never_publish_delete_or_tag(self):
        runs = "\n".join(st.get("run", "") for _, st in steps(self.rel))
        creates = [l for l in runs.splitlines() if "gh release create" in l]
        self.assertEqual(len(creates), 1)
        create_cmd = runs[runs.index("gh release create"):].split("\n          gh ")[0]
        self.assertIn("--draft", create_cmd)
        self.assertIn("--prerelease", create_cmd)
        forbidden = [r"draft\s*=\s*false", r"\"draft\"\s*:\s*false", r"--draft=false", r"gh release (edit|delete|upload)",
                     r"-X\s+DELETE", r"--method\s+DELETE", r"git\s+(push|tag)", r"/git/refs", r"--clobber",
                     r"make_latest", r"-F\s+draft", r"-f\s+draft"]
        for pat in forbidden:
            self.assertNotRegex(runs, pat)
        for text in (self.btext,):
            self.assertNotIn("gh release", text)
            self.assertNotRegex(text, r"git\s+(push|tag)")
        # The only PATCH changes the title (name), re-sends the same tag name (a draft PATCH without it
        # resets the tag to "untagged-..."), and nothing else; the result is checked afterwards.
        patches = [l for l in runs.splitlines() if "-X PATCH" in l]
        self.assertEqual(len(patches), 1)
        self.assertRegex(patches[0], r'-X PATCH "repos/\$REPO/releases/\$ID" -f name="[^"]*" -f tag_name="\$TAG" >/dev/null$')
        self.assertIn("[.draft, .prerelease, .tag_name]", runs)

    def test_no_untrusted_expressions_in_scripts(self):
        # Inputs and event data reach scripts only through env (no template injection).
        for doc in (self.rel, self.build):
            for j, st in steps(doc):
                run = st.get("run", "")
                self.assertNotRegex(run, r"\$\{\{\s*(inputs|github\.event|needs|steps)\.", f"{j}: expression in run")

    def test_actions_pinned_like_ci(self):
        pins = ci_pins()
        for doc in (self.rel, self.build):
            for j, st in steps(doc):
                u = st.get("uses")
                if not u:
                    continue
                m = SHA_USE.match(u)
                self.assertIsNotNone(m, f"{j}: {u} must be pinned by full commit SHA")
                self.assertIn(m.group(1), pins, f"{j}: {m.group(1)} is not used in ci.yml")
                self.assertIn(m.group(2), pins[m.group(1)], f"{j}: {u} differs from the ci.yml pin")
                if m.group(1) == "actions/checkout":
                    self.assertIs(st["with"]["persist-credentials"], False, j)

    def test_ci_and_release_use_the_same_go(self):
        with open(os.path.join(ROOT, "packaging", "release", "toolchain.env"), encoding="utf-8") as f:
            pin = re.search(r"^GO_VERSION=(\S+)$", f.read(), re.M).group(1)
        versions = [st["with"]["go-version"] for _, st in steps(self.ci) if st.get("uses", "").startswith("actions/setup-go")]
        self.assertTrue(versions)
        for v in versions:
            self.assertEqual(str(v), pin, "ci.yml go-version must equal GO_VERSION in toolchain.env (no floating .x)")

    def test_ci_and_release_use_the_same_node(self):
        # ci.yml used node-version '22', so its check and browser-e2e jobs ran whatever 22.x
        # setup-node resolved (v22.23.5 on 2026-11-27), not the release toolchain.
        with open(os.path.join(ROOT, "packaging", "release", "toolchain.env"), encoding="utf-8") as f:
            pin = re.search(r"^NODE_VERSION=(\S+)$", f.read(), re.M).group(1)
        versions = [st["with"]["node-version"] for _, st in steps(self.ci) if st.get("uses", "").startswith("actions/setup-node")]
        self.assertTrue(versions)
        for v in versions:
            self.assertEqual(str(v), pin, "ci.yml node-version must equal NODE_VERSION in toolchain.env (no floating major)")

    def test_rust_pin_matches_the_crate_toolchain(self):
        with open(os.path.join(ROOT, "packaging", "release", "toolchain.env"), encoding="utf-8") as f:
            pin = re.search(r"^RUST_VERSION=(\S+)$", f.read(), re.M).group(1)
        with open(os.path.join(ROOT, "backend", "audit-retention", "rust-toolchain.toml"), encoding="utf-8") as f:
            channel = re.search(r'^channel = "([^"]+)"$', f.read(), re.M).group(1)
        self.assertEqual(channel, pin, "rust-toolchain.toml must pin RUST_VERSION from toolchain.env")
        for text in (self.ctext, self.btext):
            self.assertIn("RUST_VERSION", text, "CI and release builds install the pinned Rust toolchain")
            self.assertNotRegex(text, r"curl[^\n]*\|\s*(ba)?sh", "no curl|sh installers")

    def test_primary_server(self):
        smoke = subprocess.check_output(["make", "-n", "systemd-smoke"], cwd=ROOT, text=True,
                                        env={k: v for k, v in os.environ.items() if k != "REL"})
        self.assertIn('systemd-container.sh "stonking"', smoke)
        jobs = self.ci["jobs"]
        for job, command in (("systemd-ubuntu-2610", "m2-service-ops.sh"),
                             ("upgrade-ubuntu", "--upgrade /tmp/old.deb"),
                             ("browser-e2e", "tests/e2e/run-m1-e2e.sh")):
            body = "\n".join(s.get("run", "") for s in jobs[job]["steps"])
            self.assertIn("systemd-container.sh stonking", body)
            self.assertIn(command, body)
            self.assertEqual(jobs[job]["runs-on"], "ubuntu-26.04")
        self.assertIn("Ubuntu 26.10 server container, Ubuntu 26.04 host browser", self.ctext)
        driver = (Path(ROOT) / "dev/vm/run-m1-validation.sh").read_text()
        for check in ("ubuntu:$rel:$cn", "test -e /etc/hc-disposable", "systemd-detect-virt --vm",
                      '"$vm" verify-disk'):
            self.assertLess(driver.index(check), driver.index("sudo rm -rf /opt/hc"))
        self.assertIn("hc-test-u2610 26.10", (Path(ROOT) / "dev/vm/README.md").read_text())

    def test_boot_guard(self):
        script = (Path(ROOT) / "tests/e2e/run-m1-e2e.sh").read_text()
        self.assertIn("ubuntu:26.10:stonking", script)
        for path in ("tests/e2e/run-m1-e2e.sh", "dev/disposable/systemd-container.sh"):
            script = (Path(ROOT) / path).read_text()
            self.assertIn("--cgroupns=private", script)
            self.assertNotIn("/sys/fs/cgroup:", script)
            guard = script.split("done\n", 1)[1].split("docker cp", 1)[0]
            self.assertIn("docker logs", guard)
            self.assertIn("exit 1", guard)

    def test_verify_isolation(self):
        verify = self.build["jobs"]["verify"]
        self.assertNotIn("container", verify)
        script, = [s["run"] for s in verify["steps"] if "run" in s]
        self.assertNotRegex(script, r"(?i)token|secrets\.|--privileged|docker\.sock|--env-file")
        dockerfile = (Path(ROOT) / "dev/disposable/images/release-verify.Dockerfile").read_text()
        self.assertIn('docker build -q --build-arg "uid=$(id -u)" - < dev/disposable/images/release-verify.Dockerfile', script)
        self.assertEqual(script.count("env -i "), 2)
        self.assertNotRegex(dockerfile, r"(?im)^(ARG (?!uid$)|COPY |ADD )|--trusted-host|allow-unauthenticated")
        self.assertRegex(dockerfile, r"snapshot.debian.org/archive/debian/[0-9]{8}T[0-9]{6}Z/")
        self.assertIn("--require-hashes --no-deps --only-binary=:all:", dockerfile)
        wheels = re.findall(r"([\w.-]+==[0-9.]+) --hash=sha256:[0-9a-f]{64}'", dockerfile)
        self.assertEqual(len(set(wheels)), 12)
        self.assertEqual(dockerfile.count("=="), len(wheels))
        self.assertIn("pip freeze --all", script)
        self.assertIn("verification image=$image", script)
        self.assertIn("sha256sum --strict -c SHA256SUMS", script)
        self.assertIn("sha256sum -c --strict SHA256SUMS", self.text)
        self.assertIn('--user "$(id -u):$(id -g)"', script)
        for flag in ("--network=none", "--cap-drop=ALL", "--security-opt=no-new-privileges",
                     "snapshot.debian.org", "signed-by=", "USER verifier", "spdx-tools==0.8.3",
                     "pip check", "diff -u", "release-tool.py assemble", "verify --dir",
                     "negative-tests.sh", "version-order-test.sh", "release-tool.py notes"):
            self.assertIn(flag, script + dockerfile)
        inner = script.split("<<'VERIFY'\n")[1].split("\nVERIFY")[0]
        self.assertLess(inner.index('test "$(id -u)" -ne 0'), inner.index("diff -u"))
        subprocess.run(["bash", "-n"], input=inner, text=True, check=True)

    def test_debian_build_execution(self):
        helper = (Path(ROOT) / "dev/disposable/build-trixie.sh").read_text()
        dockerfile = (Path(ROOT) / "dev/disposable/images/release-verify.Dockerfile").read_text()
        image = dockerfile.split("FROM docker.io/library/")[1].splitlines()[0]
        self.assertRegex(image, r"^debian:trixie@sha256:[0-9a-f]{64}$")
        self.assertIn("FROM docker.io/library/" + image + "\n", helper)
        for flag in ("USER builder", "GITHUB_ACTIONS=true", "GOTOOLCHAIN=local",
                     "--cap-drop=ALL", "bash -euo pipefail", "debian:13:trixie"):
            self.assertIn(flag, helper)
        self.assertNotRegex(helper, r"--privileged|docker\.sock")
        self.assertEqual(self.build["jobs"]["build"]["strategy"]["matrix"]["run"], ["a", "b"])
        self.assertEqual(self.build["jobs"]["verify"]["defaults"]["run"]["shell"], "bash")
        for doc, job, commands in (
            (self.ci, "check", ["make " + t for t in (
                "lint", "build", "test-go", "test-rust", "test-retention-xcheck", "fuzz",
                "test-frontend", "test-release", "security", "repro-check", "deb")]),
            (self.rel, "gate", ["make check"]),
            (self.build, "build", ['scripts/release-bundle.sh "$VERSION" dist/release']),
        ):
            step, = [s for s in doc["jobs"][job]["steps"] if "build-trixie.sh" in s.get("run", "")]
            self.assertEqual(step["shell"], "bash")
            body = step["run"].split("""dev/disposable/build-trixie.sh "$RUST_VERSION" <<'BUILD'\n""")[1]
            script, end = body.split("\nBUILD\n")
            self.assertFalse(end.strip())
            self.assertIn("check-toolchain packaging/release/toolchain.env", script)
            for command in commands:
                self.assertIn(command, script.splitlines())
            subprocess.run(["bash", "-n"], input=script, text=True, check=True)

    def test_active_targets(self):
        for text in (self.ctext, self.text, self.btext):
            self.assertNotRegex(text, r"(?i)bookworm|oldstable|noble|\b24\.?04\b|debian[:/-](12|stable|latest)\b")
        jobs = self.ci["jobs"]
        rows = jobs["install-matrix"]["strategy"]["matrix"]["include"]
        self.assertCountEqual([r["os"] for r in rows], [
            "debian:13:trixie", "ubuntu:22.04:jammy", "ubuntu:26.04:resolute", "ubuntu:26.10:stonking"])
        for row in rows:
            distro, version, codename = row["os"].split(":")
            tag = codename if distro == "debian" else version
            self.assertRegex(row["image"], "^" + re.escape(distro + ":" + tag) + r"@sha256:[a-f0-9]{64}$")
        for job in ("systemd-ubuntu-2604", "systemd-ubuntu-2610", "upgrade-ubuntu", "browser-e2e"):
            self.assertIn(job, jobs)
        dev = Path(ROOT) / "dev"
        stages = (dev / "traefik-core.Dockerfile").read_text()
        for tag in ("golang:1.26.11", "node:22.23.3"):
            self.assertRegex(stages, r"FROM docker.io/library/" + re.escape(tag) + r"-trixie@sha256:[a-f0-9]{64} AS ")
        for path in (dev / "disposable/images").glob("*.Dockerfile"):
            if path.name.startswith(("ubuntu-", "debian-")):
                self.assertIn(path.read_text().split("FROM ")[1].splitlines()[0], [r["image"] for r in rows])
        for path in [*dev.rglob("*.Dockerfile"), *dev.rglob("*.sh"), Path(ROOT) / "Makefile",
                     Path(ROOT) / "tests/e2e/run-m1-e2e.sh"]:
            self.assertNotRegex(path.name + path.read_text(), r"(?i)bookworm|oldstable|noble|ubuntu[-:]24\.?04|debian[-:]12\b")

    def test_release_selectors(self):
        vm = os.path.join(ROOT, "dev/vm/hc-vm.sh")
        for version, expected in (("22.04", "jammy"), ("26.04", "resolute"), ("26.10", "stonking")):
            self.assertEqual(subprocess.check_output([vm, "codename", version], text=True).strip(), expected)
        for target in ("24.04", "noble", "bookworm", "oldstable", "12", "ubuntu-2404", "resolute jammy"):
            for cmd in ([vm, "codename", target], ["make", "-n", "systemd-smoke", "REL=" + target]):
                r = subprocess.run(cmd, cwd=ROOT, text=True, capture_output=True)
                self.assertNotEqual(r.returncode, 0, cmd)
                self.assertIn("unsupported", r.stderr)
        self.assertIn("systemd-container.sh \"resolute\"", subprocess.check_output(
            ["make", "-n", "systemd-smoke", "REL=resolute"], cwd=ROOT, text=True, env={"PATH": os.environ["PATH"]}))

    def test_build_uses_exact_toolchain(self):
        for j, st in steps(self.build):
            u = st.get("uses", "")
            if u.startswith("actions/setup-go"):
                self.assertEqual(st["with"]["go-version"], "${{ steps.pins.outputs.go }}")
            if u.startswith("actions/setup-node"):
                self.assertEqual(st["with"]["node-version"], "${{ steps.pins.outputs.node }}")
                self.assertIs(st["with"]["package-manager-cache"], False)
        self.assertIn("check-toolchain packaging/release/toolchain.env", self.btext)
        self.assertIn("--require-tools", self.btext)
        self.assertIn("negative-tests.sh", self.btext)


if __name__ == "__main__":
    unittest.main()
