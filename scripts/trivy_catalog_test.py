#!/usr/bin/env python3
"""Tests for trivy-catalog.py."""
import json
import os
import subprocess
import sys
import tempfile
import unittest


SCRIPT = os.path.join(os.path.dirname(__file__), "trivy-catalog.py")


def run(*args):
    p = subprocess.run(
        [sys.executable, SCRIPT] + list(args),
        capture_output=True,
        text=True,
    )
    return p


class ListTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix="trivy-test-list-")
        apps = os.path.join(self.tmp, "install", "docker-apps")
        os.makedirs(apps)

        os.makedirs(os.path.join(apps, "app1"))
        with open(os.path.join(apps, "app1", "compose.yml.tmpl"), "w") as f:
            f.write(
                "services:\n"
                "  app:\n"
                "    image: {{ .ImageChannel }}\n"
                "  db:\n"
                "    image: mariadb:11@sha256:be1ef4fe5f14589325c08a41c76334097ce66c86264b75e1d28342c742782a61\n"
                "  cache:\n"
                "    image: foo:latest\n"
            )
        with open(os.path.join(apps, "app1", "app.yaml"), "w") as f:
            f.write(
                "image_channel: nextcloud:35-apache@sha256:8b59ac6b521409e84ae084429f1cc9e4b381aa39d836ac38f7a03e9fb913fd9f\n"
            )

        os.makedirs(os.path.join(apps, "app2"))
        with open(os.path.join(apps, "app2", "compose.yml.tmpl"), "w") as f:
            f.write(
                "services:\n"
                "  app:\n"
                "    image: {{ .ImageChannel }}\n"
                "  db:\n"
                "    image: redis:7-alpine@sha256:6ab0b6e7381779332f97b8ca76193e45b0756f38d4c0dcda72dbb3c32061ab99\n"
            )
        with open(os.path.join(apps, "app2", "app.yaml"), "w") as f:
            f.write(
                "image_channel: ghost:6-alpine@sha256:2635831f987462e24a9f04dc168d197e67d2e704b1f078bedc9f673fbcbe9708\n"
                "held_tracks:\n"
                "  - track: \"5\"\n"
                "    image_channel: ghost:5-alpine@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"
            )

    def tearDown(self):
        import shutil

        shutil.rmtree(self.tmp, ignore_errors=True)

    def test_list_basic(self):
        p = run("--root", self.tmp, "list")
        self.assertEqual(p.returncode, 0)

        lines = [l for l in p.stdout.strip().split("\n") if l]
        self.assertEqual(len(lines), 5)
        self.assertIn(
            "ghost:5-alpine@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
            lines,
        )
        self.assertIn(
            "ghost:6-alpine@sha256:2635831f987462e24a9f04dc168d197e67d2e704b1f078bedc9f673fbcbe9708",
            lines,
        )
        self.assertIn(
            "mariadb:11@sha256:be1ef4fe5f14589325c08a41c76334097ce66c86264b75e1d28342c742782a61",
            lines,
        )
        self.assertIn(
            "nextcloud:35-apache@sha256:8b59ac6b521409e84ae084429f1cc9e4b381aa39d836ac38f7a03e9fb913fd9f",
            lines,
        )
        self.assertIn(
            "redis:7-alpine@sha256:6ab0b6e7381779332f97b8ca76193e45b0756f38d4c0dcda72dbb3c32061ab99",
            lines,
        )

        self.assertIn("skipped", p.stderr)
        self.assertIn("foo:latest", p.stderr)

    def test_list_rejects_invalid_refs(self):
        apps = os.path.join(self.tmp, "install", "docker-apps")
        os.makedirs(os.path.join(apps, "badref"), exist_ok=True)
        sha = "a" * 64
        with open(os.path.join(apps, "badref", "compose.yml.tmpl"), "w") as f:
            f.write(
                "services:\n"
                "  a:\n"
                f'    image: "BAD:name@sha256:{sha}"\n'
                "  b:\n"
                f"    image: valid:name@sha256:{sha}\n"
                "  c:\n"
                f'    image: "in;jection@sha256:{sha}"\n'
                "  d:\n"
                f"    image: has space@sha256:{sha}\n"
                "  e:\n"
                f"    image: foo:bar$(whoami)@sha256:{sha}\n"
            )
        p = run("--root", self.tmp, "list")
        self.assertEqual(p.returncode, 0)
        lines = [l for l in p.stdout.strip().split("\n") if l]
        self.assertIn(
            f"valid:name@sha256:{sha}",
            lines,
        )
        stderr = p.stderr
        self.assertIn("BAD:name", stderr)
        self.assertIn("in;jection", stderr)
        self.assertIn(": has\n", stderr)
        self.assertIn("foo:bar$(whoami)", stderr)


class ListBaseRefTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix="trivy-test-base-")
        subprocess.run(["git", "init", "-b", "main"], cwd=self.tmp, check=True)
        subprocess.run(
            ["git", "config", "user.email", "test@test.invalid"],
            cwd=self.tmp,
            check=True,
        )
        subprocess.run(
            ["git", "config", "user.name", "Test"],
            cwd=self.tmp,
            check=True,
        )

        apps = os.path.join(self.tmp, "install", "docker-apps")
        os.makedirs(os.path.join(apps, "app1"))
        with open(os.path.join(apps, "app1", "app.yaml"), "w") as f:
            f.write(
                "image_channel: mariadb:11@sha256:be1ef4fe5f14589325c08a41c76334097ce66c86264b75e1d28342c742782a61\n"
            )
        with open(os.path.join(apps, "app1", "icon.png"), "wb") as f:
            f.write(b"\x89PNG\r\n\x1a\n\x00\xff")
        subprocess.run(
            ["git", "add", "."], cwd=self.tmp, check=True
        )
        subprocess.run(
            ["git", "commit", "-m", "first"], cwd=self.tmp, check=True
        )

        with open(os.path.join(apps, "app1", "app.yaml"), "a") as f:
            f.write(
                "held_tracks:\n"
                "  - track: \"5\"\n"
                "    image_channel: redis:7@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"
            )
        subprocess.run(
            ["git", "add", "."], cwd=self.tmp, check=True
        )
        subprocess.run(
            ["git", "commit", "-m", "add held track"], cwd=self.tmp, check=True
        )

    def tearDown(self):
        import shutil

        shutil.rmtree(self.tmp, ignore_errors=True)

    def test_list_base_ref(self):
        base = subprocess.run(
            ["git", "rev-parse", "HEAD~1"],
            capture_output=True,
            text=True,
            cwd=self.tmp,
            check=True,
        ).stdout.strip()
        p = run("--root", self.tmp, "list", "--base-ref", base)
        self.assertEqual(p.returncode, 0)
        lines = [l for l in p.stdout.strip().split("\n") if l]
        self.assertEqual(len(lines), 1)
        self.assertIn("redis:7", lines[0])


class ReportTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix="trivy-test-report-")
        os.makedirs(self.tmp, exist_ok=True)

    def tearDown(self):
        import shutil

        shutil.rmtree(self.tmp, ignore_errors=True)

    def test_report(self):
        # Report 1: CRITICAL+fixed, HIGH+unfixed (should not count), duplicate CVE
        report1 = {
            "ArtifactName": "mariadb:11",
            "DBUpdatedAt": "2026-12-20T00:00:00Z",
            "Results": [
                {
                    "Target": "mariadb:11 (debian 12.8)",
                    "Vulnerabilities": [
                        {
                            "VulnerabilityID": "CVE-2026-10000",
                            "PkgName": "libssl3",
                            "Severity": "CRITICAL",
                            "FixedVersion": "3.4.0-1",
                        },
                        {
                            "VulnerabilityID": "CVE-2026-10000",
                            "PkgName": "libssl3",
                            "Severity": "CRITICAL",
                            "FixedVersion": "3.4.0-1",
                        },
                        {
                            "VulnerabilityID": "CVE-2026-20000",
                            "PkgName": "perl-base",
                            "Severity": "HIGH",
                            "FixedVersion": "",
                        },
                        {
                            "VulnerabilityID": "CVE-2026-30000",
                            "PkgName": "libc6",
                            "Severity": "HIGH",
                            "FixedVersion": "2.40-1",
                        },
                    ],
                }
            ],
        }
        with open(os.path.join(self.tmp, "1.json"), "w") as f:
            json.dump(report1, f)
        with open(os.path.join(self.tmp, "1.ref"), "w") as f:
            f.write(
                "mariadb:11@sha256:be1ef4fe5f14589325c08a41c76334097ce66c86264b75e1d28342c742782a61\n"
            )

        # Report 2: clean
        report2 = {
            "ArtifactName": "redis:7-alpine",
            "Results": [],
        }
        with open(os.path.join(self.tmp, "2.json"), "w") as f:
            json.dump(report2, f)
        with open(os.path.join(self.tmp, "2.ref"), "w") as f:
            f.write(
                "redis:7-alpine@sha256:6ab0b6e7381779332f97b8ca76193e45b0756f38d4c0dcda72dbb3c32061ab99\n"
            )

        # Report 3: .err file (scan failed)
        with open(os.path.join(self.tmp, "3.err"), "w") as f:
            f.write("FATAL: unable to fetch image: timeout\n")
        with open(os.path.join(self.tmp, "3.ref"), "w") as f:
            f.write(
                "nginx:1.30-alpine@sha256:3bc3836dc0be3b811f238210360bf8e7ca8a2d0effdae46160bf1f3578710051\n"
            )

        p = run("report", self.tmp)
        self.assertEqual(p.returncode, 0)

        output = p.stdout
        self.assertIn("mariadb:11", output)
        self.assertIn("1", output)  # CRITICAL count
        self.assertIn("CVE-2026-10000", output)
        self.assertIn("libssl3 fix 3.4.0-1", output)
        self.assertIn("CVE-2026-30000", output)
        self.assertIn("libc6 fix 2.40-1", output)
        self.assertNotIn("CVE-2026-20000", output)  # unfixed, not counted
        self.assertIn("redis:7-alpine", output)
        self.assertIn("Images that could not be scanned", output)
        self.assertIn("FATAL", output)

    def test_report_empty_dir(self):
        p = run("report", os.path.join(self.tmp, "nonexistent"))
        self.assertEqual(p.returncode, 0)
        self.assertIn("No results directory", p.stdout)


if __name__ == "__main__":
    unittest.main()