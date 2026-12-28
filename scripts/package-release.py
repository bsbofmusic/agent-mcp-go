#!/usr/bin/env python3
"""Build Linux release archives and SHA-256 checksums."""
import argparse
import gzip
import hashlib
import io
import json
import os
from pathlib import Path
import re
import subprocess
import tarfile
import tempfile

ROOT = Path(__file__).resolve().parent.parent
ARCHITECTURES = ("amd64", "arm64")
BINARY = "agent-mcp-go"
CHECKSUMS = "checksums.txt"
FILES = (
    "README.md",
    "README.zh-CN.md",
    "assets/amg-hero.webp",
    "assets/amg-open-architecture.svg",
    "LICENSE",
    "NOTICE",
    "CHANGELOG.md",
    "config.example.json",
    "docs/configuration.md",
    "docs/integrations.md",
    "docs/security.md",
    "systemd/agent-mcp-go.service.example",
)


def run(*args):
    return subprocess.check_output(args, cwd=ROOT, text=True)


def modules():
    # Download the full license inventory against a temporary module file.
    # go mod download all can add checksums for modules not used by the build.
    with tempfile.TemporaryDirectory(prefix="amg-license-mod-") as temp:
        mod = Path(temp) / "go.mod"
        for name in ("go.mod", "go.sum"):
            (mod.parent / name).write_bytes((ROOT / name).read_bytes())
        mod_flag = "-modfile=" + str(mod)
        run("go", "mod", "download", mod_flag, "all")
        pending = run("go", "list", mod_flag, "-mod=readonly", "-m", "-json", "all").lstrip()
    decoder = json.JSONDecoder()
    while pending:
        module, end = decoder.raw_decode(pending)
        yield module
        pending = pending[end:].lstrip()


def extract_changelog_section(version):
    lines = (ROOT / "CHANGELOG.md").read_text(encoding="utf-8").splitlines()
    header = "## " + version
    capturing = False
    collected = []
    for line in lines:
        if not capturing:
            if line.strip() == header:
                capturing = True
            continue
        if line.startswith("## "):
            break
        collected.append(line)
    return "\n".join(collected).strip()


def render_direct_modules_table(all_modules):
    direct = sorted(
        (m for m in all_modules if not m.get("Main") and not m.get("Indirect")),
        key=lambda m: m["Path"],
    )
    rows = ["### Direct Go modules", "", "| Module | Version |", "| --- | --- |"]
    for mod in direct:
        rows.append(f"| `{mod['Path']}` | `{mod['Version']}` |")
    return "\n".join(rows)


def dependency_notices(all_modules):
    notices = []
    for module in all_modules:
        if module.get("Main"):
            continue
        directory = Path(module["Dir"])
        licenses = sorted(f for f in directory.iterdir() if f.is_file() and f.name.upper().startswith(("LICENSE", "LICENCE", "COPYING", "NOTICE", "PATENTS")))
        if not licenses:
            raise SystemExit("Missing dependency license: " + module["Path"])
        notices.append("\n===== " + module["Path"] + " " + module["Version"] + " =====\n")
        for license_file in licenses:
            notices.append("\n--- " + license_file.name + " ---\n" + license_file.read_text() + "\n")
    return "".join(notices).encode()


def archive_name(tag, goarch):
    return f"{BINARY}-{tag}-linux-{goarch}.tar.gz"


def write_archive(archive, payloads):
    with archive.open("wb") as raw, gzip.GzipFile(filename="", mode="wb", fileobj=raw, mtime=0) as zipped, tarfile.open(mode="w", fileobj=zipped) as tar:
        for name, content in sorted(payloads.items()):
            info = tarfile.TarInfo(name)
            info.size = len(content)
            info.mode = 0o755 if name == BINARY else 0o644
            info.mtime = 0
            tar.addfile(info, io.BytesIO(content))


def package_release(tag, output):
    version = tag.removeprefix("v")
    all_modules = list(modules())
    common = {name: (ROOT / name).read_bytes() for name in FILES}
    common["VERSION"] = (version + "\n").encode()
    common["THIRD_PARTY_LICENSES.txt"] = dependency_notices(all_modules)
    digests = {}
    with tempfile.TemporaryDirectory(prefix=".amg-release-", dir=output.parent) as temp:
        stage = Path(temp) / "assets"
        stage.mkdir()
        binary = Path(temp) / BINARY
        for goarch in ARCHITECTURES:
            env = dict(os.environ, GOOS="linux", GOARCH=goarch, CGO_ENABLED="0", GOAMD64="v1", GOARM64="v8.0")
            subprocess.run(
                ["go", "build", "-mod=readonly", "-buildvcs=false", "-trimpath", "-o", str(binary), "."],
                cwd=ROOT, env=env, check=True,
            )
            archive = stage / archive_name(tag, goarch)
            write_archive(archive, {**common, BINARY: binary.read_bytes()})
            digests[archive.name] = hashlib.sha256(archive.read_bytes()).hexdigest()
        (stage / CHECKSUMS).write_text("".join(f"{digest}  {name}\n" for name, digest in digests.items()), encoding="utf-8")
        section = extract_changelog_section(version)
        if section:
            notes = section + "\n\n" + render_direct_modules_table(all_modules) + "\n"
            (stage / "release-notes.md").write_text(notes, encoding="utf-8")
        # Same-filesystem rename publishes the complete set and refuses to replace a nonempty directory.
        stage.rename(output)
    for name, digest in digests.items():
        print(f"{name}  sha256={digest}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("tag", help="release tag, for example v1.0.0")
    parser.add_argument("--output-dir", type=Path, default=ROOT / "dist", help="absent or empty output directory (default: dist)")
    parser.add_argument("--list-assets", action="store_true", help="print exact upload filenames, one per line, without building")
    args = parser.parse_args()
    if not re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+", args.tag):
        parser.error("tag must be vMAJOR.MINOR.PATCH")
    if args.list_assets:
        for goarch in ARCHITECTURES:
            print(archive_name(args.tag, goarch))
        print(CHECKSUMS)
        return
    output = args.output_dir.absolute()
    if output.is_symlink() or (output.exists() and (not output.is_dir() or any(output.iterdir()))):
        parser.error("output directory must be absent or empty and must not be a symlink")
    version = re.search(r'const version = "([^"]+)"', (ROOT / "main.go").read_text(encoding="utf-8"))
    if not version or args.tag != "v" + version.group(1):
        parser.error("tag must match main.go version")
    if run("go", "env", "GOHOSTOS").strip() != "linux":
        parser.error("release packaging is supported from Linux")
    output.parent.mkdir(parents=True, exist_ok=True)
    package_release(args.tag, output)


if __name__ == "__main__":
    main()
