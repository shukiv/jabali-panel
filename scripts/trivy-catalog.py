#!/usr/bin/env python3
"""trivy-catalog.py — list and report Docker-apps catalog images for advisory scanning.

list [--root DIR] [--base-ref REF]:
  Parse compose.yml.tmpl and app.yaml, print deduplicated image references.
  With --base-ref, print only those added since REF.

report RESULTS_DIR:
  Read Trivy JSON reports and *.err files, print Markdown for $GITHUB_STEP_SUMMARY.
"""
import argparse
import json
import os
import re
import subprocess
import sys

IMAGE_RE = re.compile(r"^\s*image:\s*(\S+)", re.MULTILINE)
CHANNEL_RE = re.compile(r"^\s*image_channel:\s*(\S+)", re.MULTILINE)
DIGEST_RE = re.compile(
    r"^[a-z0-9][a-z0-9._/-]*(:[A-Za-z0-9._-]+)?@sha256:[0-9a-f]{64}$"
)


def strip_quotes(s):
    if len(s) >= 2 and s[0] == s[-1] and s[0] in ('"', "'"):
        return s[1:-1]
    return s


def get_working_images(root):
    refs = set()
    apps_dir = os.path.join(root, "install", "docker-apps")
    if not os.path.isdir(apps_dir):
        return set()
    for entry in sorted(os.listdir(apps_dir)):
        d = os.path.join(apps_dir, entry)
        if not os.path.isdir(d):
            continue

        compose_path = os.path.join(d, "compose.yml.tmpl")
        if os.path.isfile(compose_path):
            with open(compose_path) as f:
                content = f.read()
            for m in IMAGE_RE.finditer(content):
                ref = m.group(1)
                if "{{" in ref:
                    continue
                ref = strip_quotes(ref)
                if DIGEST_RE.match(ref):
                    refs.add(ref)
                else:
                    print(
                        f"skipped (not pinned by digest): {ref}",
                        file=sys.stderr,
                    )

        app_yaml = os.path.join(d, "app.yaml")
        if os.path.isfile(app_yaml):
            with open(app_yaml) as f:
                content = f.read()
            for m in CHANNEL_RE.finditer(content):
                ref = m.group(1)
                ref = strip_quotes(ref)
                if DIGEST_RE.match(ref):
                    refs.add(ref)
                else:
                    print(
                        f"skipped (not pinned by digest): {ref}",
                        file=sys.stderr,
                    )

    return refs


def get_base_images(root, ref):
    refs = set()
    result = subprocess.run(
        [
            "git",
            "ls-tree",
            "-r",
            "--name-only",
            ref,
            "--",
            "install/docker-apps",
        ],
        capture_output=True,
        text=True,
        cwd=root,
    )
    if result.returncode != 0:
        print(
            f"git ls-tree failed: {result.stderr.strip()}",
            file=sys.stderr,
        )
        return set()
    for path in result.stdout.strip().split("\n"):
        if not path:
            continue
        name = os.path.basename(path)
        if name not in ("compose.yml.tmpl", "app.yaml"):
            continue
        result2 = subprocess.run(
            ["git", "show", f"{ref}:{path}"],
            capture_output=True,
            cwd=root,
        )
        if result2.returncode != 0:
            continue
        content = result2.stdout.decode("utf-8", errors="replace")
        if name == "compose.yml.tmpl":
            for m in IMAGE_RE.finditer(content):
                refval = m.group(1)
                if "{{" in refval:
                    continue
                refval = strip_quotes(refval)
                if DIGEST_RE.match(refval):
                    refs.add(refval)
        elif name == "app.yaml":
            for m in CHANNEL_RE.finditer(content):
                refval = m.group(1)
                refval = strip_quotes(refval)
                if DIGEST_RE.match(refval):
                    refs.add(refval)
    return refs


def cmd_list(args):
    root = args.root
    working = get_working_images(root)
    if args.base_ref:
        base = get_base_images(root, args.base_ref)
        images = sorted(working - base)
    else:
        images = sorted(working)
    for img in images:
        print(img)


ANSI_RE = re.compile(r"\x1b\[[0-?]*[ -/]*[@-~]")
CTRL_RE = re.compile(r"[\x00-\x08\x0b-\x1f\x7f]")


def short_ref(ref):
    """name:tag@<12 hex> for a digest ref, last path component otherwise."""
    ref = (ref or "").strip()
    if not ref:
        return "(unknown)"
    name, sep, digest = ref.partition("@")
    last = name.rsplit("/", 1)[-1]
    if not sep:
        return last
    return f"{last}@{digest.split(':', 1)[-1][:12]}"


def error_line(text):
    """One table-safe line out of a Trivy stderr dump."""
    text = ANSI_RE.sub("", text or "")
    lines = [ln.strip() for ln in text.splitlines() if ln.strip()]
    pick = "(empty)"
    if lines:
        pick = lines[-1]
        for ln in reversed(lines):
            if "FATAL" in ln or "ERROR" in ln:
                pick = ln
                break
    pick = " ".join(pick.split())
    pick = CTRL_RE.sub("", pick).replace("`", "'").replace("|", "\\|")
    if len(pick) > 300:
        pick = pick[:300] + "\u2026"
    return pick


def trivy_version_line(results_dir):
    try:
        with open(os.path.join(results_dir, "trivy-version.json")) as f:
            data = json.load(f)
        version = str(data.get("Version") or "")
        updated = str((data.get("VulnerabilityDB") or {}).get("UpdatedAt") or "")
    except (OSError, ValueError, AttributeError):
        return ""
    if not version:
        return ""
    line = f"**Trivy** {version}"
    if updated:
        line += f", DB {updated[:10]}"
    return line


def cmd_report(args):
    results_dir = args.results_dir
    if not os.path.isdir(results_dir):
        print("No results directory found.")
        return

    version_line = trivy_version_line(results_dir)
    image_entries = []
    errors = []

    num = 0
    while True:
        num += 1
        json_path = os.path.join(results_dir, f"{num}.json")
        ref_path = os.path.join(results_dir, f"{num}.ref")
        err_path = os.path.join(results_dir, f"{num}.err")

        if not os.path.isfile(json_path) and not os.path.isfile(err_path):
            break

        ref_str = ""
        if os.path.isfile(ref_path):
            ref_str = open(ref_path).readline().strip()

        if os.path.isfile(err_path):
            err_content = open(err_path).read().strip()
            image_tag = short_ref(ref_str)
            first_line = error_line(err_content)
            errors.append((image_tag, first_line))
            continue

        if not os.path.isfile(json_path):
            continue

        try:
            with open(json_path) as f:
                report = json.load(f)
        except (OSError, ValueError):
            continue

        image_tag = short_ref(ref_str)

        totals = {"CRITICAL": 0, "HIGH": 0}
        cves = []
        seen = set()

        for result in report.get("Results") or []:
            for vuln in result.get("Vulnerabilities") or []:
                fixed_ver = vuln.get("FixedVersion", "")
                if not fixed_ver:
                    continue
                vid = vuln.get("VulnerabilityID", "")
                pkg = vuln.get("PkgName", "")
                key = (vid, pkg)
                if key in seen:
                    continue
                seen.add(key)
                sev = vuln.get("Severity", "")
                if sev in totals:
                    totals[sev] += 1
                    cves.append((sev, vid, pkg, fixed_ver))

        cves.sort(key=lambda x: (0 if x[0] == "CRITICAL" else 1, x[1]))
        cve_list = "; ".join(
            f"{cve} ({pkg} fix {fver})"
            for sev, cve, pkg, fver in cves[:5]
        ) if cves else "-"

        image_entries.append(
            (image_tag, totals["CRITICAL"], totals["HIGH"], cve_list)
        )

    # Print header
    if version_line:
        print(version_line)
        print()
    print("### Docker catalog image vulnerabilities (advisory)")
    print()
    print(
        "| Image | CRITICAL | HIGH | Fixed CVEs (up to 5) |"
    )
    print("|---|---|---|---|")
    for tag, crit, high, cve_list in image_entries:
        print(f"| `{tag}` | {crit} | {high} | {cve_list} |")
    if not image_entries:
        print("| (no results) | - | - | - |")

    if errors:
        print()
        print("### Images that could not be scanned")
        print()
        print("| Image | First error line |")
        print("|---|---|")
        for tag, first_line in errors:
            print(f"| `{tag}` | {first_line} |")


def main():
    parser = argparse.ArgumentParser(
        description="List and report Docker-apps catalog images for Trivy scanning."
    )
    parser.add_argument(
        "--root",
        default=".",
        help="repository root (default: .)",
    )
    sub = parser.add_subparsers(dest="cmd", required=True)

    p_list = sub.add_parser("list", help="list image references")
    p_list.add_argument(
        "--base-ref",
        dest="base_ref",
        default="",
        help="only print images added since this git ref",
    )

    p_report = sub.add_parser("report", help="summarise Trivy JSON reports")
    p_report.add_argument(
        "results_dir",
        help="directory with Trivy *.json and *.ref files",
    )

    args = parser.parse_args()
    if args.cmd == "list":
        cmd_list(args)
    elif args.cmd == "report":
        cmd_report(args)


if __name__ == "__main__":
    main()