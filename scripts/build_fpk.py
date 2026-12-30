#!/usr/bin/env python3
"""Build Agent2APIOpt fnOS FPK packages.

Usage:
    python3 scripts/build_fpk.py                 # amd64 (x86), runs go test first
    python3 scripts/build_fpk.py --arch arm64
    python3 scripts/build_fpk.py --arch amd64 --arch arm64
    python3 scripts/build_fpk.py --skip-tests

Output:
    dist/Agent2APIOpt-<version>-<arch>.fpk

The FPK layout follows fnpack output:
    manifest            (with md5 checksum of app.tgz)
    app.tgz             (target/ -> bin/agent2api-manager, ui/...)
    cmd/*               (0755 lifecycle scripts)
    config/privilege
    config/resource
    ICON.PNG, ICON_256.PNG
    LICENSE.upstream, UPSTREAM.txt
"""
import argparse
import hashlib
import io
import json
import os
import platform
import shutil
import struct
import subprocess
import sys
import tarfile
import time

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
PKG_DIR = os.path.join(ROOT, "packaging", "fnos")
MANAGER_DIR = os.path.join(ROOT, "manager")
BUILD_DIR = os.path.join(ROOT, ".build")
DIST_DIR = os.path.join(ROOT, "dist")

ARCHS = {
    "amd64": {"goarch": "amd64", "platform": "x86", "elf_machine": 0x3E},
    "arm64": {"goarch": "arm64", "platform": "arm", "elf_machine": 0xB7},
}

REQUIRED_CMD = (
    "main",
    "install_init",
    "install_callback",
    "upgrade_init",
    "upgrade_callback",
    "uninstall_init",
    "uninstall_callback",
    "config_init",
    "config_callback",
)


def log(msg):
    print(msg, flush=True)


def run(cmd, cwd=None, env=None):
    log("+ " + " ".join(cmd))
    proc = subprocess.run(cmd, cwd=cwd, env=env)
    if proc.returncode != 0:
        raise SystemExit(f"command failed ({proc.returncode}): {' '.join(cmd)}")


def read_version():
    with open(os.path.join(ROOT, "VERSION"), "r", encoding="utf-8") as f:
        return f.read().strip()


def build_time():
    epoch = os.environ.get("SOURCE_DATE_EPOCH", "").strip()
    if epoch.isdigit():
        return int(epoch)
    return int(time.time())


def normalize_tarinfo(ti, mode, mtime):
    ti.uid = 0
    ti.gid = 0
    ti.uname = ""
    ti.gname = ""
    ti.mtime = mtime
    ti.mode = mode
    return ti


def add_bytes(tf, name, data, mode, mtime):
    ti = tarfile.TarInfo(name)
    ti.size = len(data)
    normalize_tarinfo(ti, mode, mtime)
    tf.addfile(ti, io.BytesIO(data))


def add_file(tf, arcname, path, mode, mtime):
    with open(path, "rb") as f:
        data = f.read()
    add_bytes(tf, arcname, data, mode, mtime)


def add_dir(tf, arcname, mode, mtime):
    ti = tarfile.TarInfo(arcname)
    ti.type = tarfile.DIRTYPE
    normalize_tarinfo(ti, mode, mtime)
    tf.addfile(ti)


def make_tar_gz(entries, mtime):
    """entries: list of (kind, arcname, payload, mode)."""
    buf = io.BytesIO()
    # fnOS' own fnpack emits USTAR archives; match it byte-for-byte in format.
    with tarfile.open(fileobj=buf, mode="w:gz", format=tarfile.USTAR_FORMAT) as tf:
        for kind, arcname, payload, mode in entries:
            if kind == "dir":
                add_dir(tf, arcname, mode, mtime)
            elif kind == "bytes":
                add_bytes(tf, arcname, payload, mode, mtime)
            elif kind == "file":
                add_file(tf, arcname, payload, mode, mtime)
            else:
                raise ValueError(kind)
    return buf.getvalue()


def png_size(data):
    if data[:8] != b"\x89PNG\r\n\x1a\n" or data[12:16] != b"IHDR":
        raise ValueError("not a PNG")
    return struct.unpack(">II", data[16:24])


def build_manager(arch, version, app_stage):
    cfg = ARCHS[arch]
    bin_dir = os.path.join(app_stage, "bin")
    os.makedirs(bin_dir, exist_ok=True)
    out = os.path.join(bin_dir, "agent2api-manager")
    env = os.environ.copy()
    env["CGO_ENABLED"] = "0"
    env["GOOS"] = "linux"
    env["GOARCH"] = cfg["goarch"]
    run(
        [
            "go",
            "build",
            "-trimpath",
            "-ldflags",
            f"-s -w -X main.managerVersion={version}",
            "-o",
            out,
            ".",
        ],
        cwd=MANAGER_DIR,
        env=env,
    )
    os.chmod(out, 0o755)
    return out


def stage_app(arch, version, mtime):
    stage = os.path.join(BUILD_DIR, f"stage-app-{arch}")
    shutil.rmtree(stage, ignore_errors=True)
    os.makedirs(stage, exist_ok=True)
    build_manager(arch, version, stage)

    ui_dst = os.path.join(stage, "ui")
    os.makedirs(os.path.join(ui_dst, "images"), exist_ok=True)
    shutil.copy2(os.path.join(PKG_DIR, "ui", "config"), os.path.join(ui_dst, "config"))
    for name in ("icon-64.png", "icon-256.png"):
        shutil.copy2(os.path.join(PKG_DIR, "ui", "images", name), os.path.join(ui_dst, "images", name))

    cfg_dst = os.path.join(stage, "config")
    os.makedirs(cfg_dst, exist_ok=True)
    for name in ("privilege", "resource"):
        shutil.copy2(os.path.join(PKG_DIR, "config", name), os.path.join(cfg_dst, name))

    for expected, rel in ((64, "icon-64.png"), (256, "icon-256.png")):
        with open(os.path.join(ui_dst, "images", rel), "rb") as f:
            w, h = png_size(f.read(32))
        if (w, h) != (expected, expected):
            raise SystemExit(f"{rel} is {w}x{h}, expected {expected}x{expected}")

    # fnpack includes config/ inside app.tgz as well as in the outer FPK.
    entries = [
        ("dir", "bin", None, 0o755),
        ("file", "bin/agent2api-manager", os.path.join(stage, "bin", "agent2api-manager"), 0o755),
        ("dir", "config", None, 0o755),
        ("file", "config/privilege", os.path.join(cfg_dst, "privilege"), 0o644),
        ("file", "config/resource", os.path.join(cfg_dst, "resource"), 0o644),
        ("dir", "ui", None, 0o755),
        ("file", "ui/config", os.path.join(ui_dst, "config"), 0o644),
        ("dir", "ui/images", None, 0o755),
        ("file", "ui/images/icon-64.png", os.path.join(ui_dst, "images", "icon-64.png"), 0o644),
        ("file", "ui/images/icon-256.png", os.path.join(ui_dst, "images", "icon-256.png"), 0o644),
    ]
    return make_tar_gz(entries, mtime)


def render_manifest(arch, version, checksum):
    path = os.path.join(PKG_DIR, "manifest")
    lines = open(path, "r", encoding="utf-8").read().splitlines()
    out = []
    seen_version = seen_platform = False
    for line in lines:
        stripped = line.strip()
        if stripped.startswith("version") and "=" in line and stripped.split("=", 1)[0].strip() == "version":
            out.append(f"version               = {version}")
            seen_version = True
        elif stripped.startswith("platform") and "=" in line and stripped.split("=", 1)[0].strip() == "platform":
            out.append(f"platform              = {ARCHS[arch]['platform']}")
            seen_platform = True
        elif stripped.split("=", 1)[0].strip() == "checksum":
            continue
        else:
            out.append(line)
    if not seen_version or not seen_platform:
        raise SystemExit("manifest template missing version or platform")
    out.append(f"checksum              = {checksum}")
    text = "\n".join(out) + "\n"
    for line in text.splitlines():
        if ";" in line and not line.lstrip().startswith("#"):
            raise SystemExit("manifest value contains ';' which fnpack-style parsers truncate")
    return text.encode("utf-8")


def upstream_notice(arch, version, mtime):
    stamp = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(mtime))
    return (
        "Agent2APIOpt\n"
        "============\n\n"
        "This fnOS package is a thin launcher shell. It does NOT bundle the\n"
        "upstream Agent2API binary in the FPK itself. On first start (and on\n"
        "explicit user-triggered updates) the manager downloads the matching\n"
        "official Linux server archive from the upstream update feed:\n\n"
        "  Upstream project : https://github.com/aimod-cc/Agent2API\n"
        "  Release feed     : https://cdn.agent2api.dev/agent2api/feeds/updates/releases.json\n"
        "  License          : GNU Affero General Public License v3.0 (AGPL-3.0)\n"
        "  Copyright        : Copyright (c) 2026 aimod-cc\n\n"
        "The upstream license text is included as LICENSE.upstream in this package.\n"
        "Corresponding source for any downloaded version is available from:\n"
        "  https://github.com/aimod-cc/Agent2API\n\n"
        "Only agent2api-server and ui/** are extracted from the upstream archive.\n"
        "The upstream install.sh and systemd unit are never executed or installed.\n\n"
        f"Shell version : {version}\n"
        f"Shell arch    : {arch} (platform {ARCHS[arch]['platform']})\n"
        f"Build time    : {stamp}\n"
    ).encode("utf-8")


def stage_outer(arch, version, app_tgz, mtime):
    app_md5 = hashlib.md5(app_tgz).hexdigest()
    manifest = render_manifest(arch, version, app_md5)

    entries = [("bytes", "app.tgz", app_tgz, 0o644)]
    # Validate cmd/config templates first.
    cmd_dir = os.path.join(PKG_DIR, "cmd")
    entries.append(("dir", "cmd", None, 0o755))
    for name in REQUIRED_CMD:
        p = os.path.join(cmd_dir, name)
        if not os.path.isfile(p):
            raise SystemExit(f"missing cmd script: {name}")
        entries.append(("file", f"cmd/{name}", p, 0o755))
    entries.append(("dir", "config", None, 0o755))
    entries.append(("file", "config/privilege", os.path.join(PKG_DIR, "config", "privilege"), 0o644))
    entries.append(("file", "config/resource", os.path.join(PKG_DIR, "config", "resource"), 0o644))
    wizard_uninstall = os.path.join(PKG_DIR, "wizard", "uninstall")
    if not os.path.isfile(wizard_uninstall):
        raise SystemExit("missing wizard/uninstall")
    json.loads(open(wizard_uninstall, "r", encoding="utf-8").read())
    entries.append(("dir", "wizard", None, 0o755))
    entries.append(("file", "wizard/uninstall", wizard_uninstall, 0o644))

    for top in ("ICON.PNG", "ICON_256.PNG"):
        p = os.path.join(PKG_DIR, top)
        data = open(p, "rb").read()
        want = 64 if top == "ICON.PNG" else 256
        w, h = png_size(data)
        if (w, h) != (want, want):
            raise SystemExit(f"{top} is {w}x{h}, expected {want}x{want}")
        entries.append(("bytes", top, data, 0o644))
    entries.append(("bytes", "manifest", manifest, 0o644))
    entries.append(("file", "LICENSE.upstream", os.path.join(PKG_DIR, "LICENSE.upstream"), 0o644))
    entries.append(("bytes", "UPSTREAM.txt", upstream_notice(arch, version, mtime), 0o644))
    return manifest, make_tar_gz(entries, mtime)


def verify_fpk(path, arch, version):
    cfg = ARCHS[arch]
    with tarfile.open(path, "r:gz") as tf:
        members = {m.name: m for m in tf.getmembers()}
        required = [
            "manifest",
            "app.tgz",
            "cmd/main",
            "cmd/install_init",
            "cmd/install_callback",
            "cmd/upgrade_init",
            "cmd/upgrade_callback",
            "cmd/uninstall_init",
            "cmd/uninstall_callback",
            "wizard/uninstall",
            "config/privilege",
            "config/resource",
            "ICON.PNG",
            "ICON_256.PNG",
            "LICENSE.upstream",
            "UPSTREAM.txt",
        ]
        for need in required:
            if need not in members:
                raise SystemExit(f"verify: missing {need}")
        for name in REQUIRED_CMD:
            if not (members[f"cmd/{name}"].mode & 0o111):
                raise SystemExit(f"verify: cmd/{name} is not executable")
        manifest_text = tf.extractfile("manifest").read().decode("utf-8")
        fields = {}
        for line in manifest_text.splitlines():
            if "=" in line and not line.lstrip().startswith("#"):
                k, v = line.split("=", 1)
                fields[k.strip()] = v.strip()
        app_bytes = tf.extractfile("app.tgz").read()
        md5 = hashlib.md5(app_bytes).hexdigest()
        if fields.get("checksum") != md5:
            raise SystemExit(f"verify: manifest checksum {fields.get('checksum')} != app.tgz md5 {md5}")
        appname = "agent2apiopt"
        if fields.get("appname") != appname:
            raise SystemExit("verify: unexpected appname")
        if fields.get("display_name") != "Agent2APIOpt":
            raise SystemExit("verify: unexpected display_name")
        if fields.get("version") != version:
            raise SystemExit("verify: version mismatch")
        if fields.get("platform") != cfg["platform"]:
            raise SystemExit("verify: platform mismatch")
        if fields.get("service_port") != "3066":
            raise SystemExit("verify: service_port must be 3066")
        if fields.get("desktop_applaunchname") != f"{appname}.Application":
            raise SystemExit("verify: unexpected desktop_applaunchname")
        priv = json.loads(tf.extractfile("config/privilege").read().decode("utf-8"))
        if priv.get("username") != appname or priv.get("groupname") != appname:
            raise SystemExit("verify: config/privilege username/groupname must match appname")
        wizard_steps = json.loads(tf.extractfile("wizard/uninstall").read().decode("utf-8"))
        actions = set()
        for step in wizard_steps if isinstance(wizard_steps, list) else []:
            for item in step.get("items", []):
                if item.get("field") == "wizard_data_action":
                    actions = {opt.get("value") for opt in item.get("options", [])}
        if actions != {"keep", "delete"}:
            raise SystemExit("verify: wizard/uninstall must offer keep/delete choices")

        with tarfile.open(fileobj=io.BytesIO(app_bytes), mode="r:gz") as app:
            im = {m.name: m for m in app.getmembers()}
            binfo = im.get("bin/agent2api-manager")
            if not binfo or not binfo.isfile():
                raise SystemExit("verify: missing bin/agent2api-manager")
            if not (binfo.mode & 0o111):
                raise SystemExit("verify: manager binary is not executable")
            data = app.extractfile(binfo).read()
            if data[:4] != b"\x7fELF":
                raise SystemExit("verify: manager is not ELF")
            machine = struct.unpack("<H", data[18:20])[0]
            if machine != cfg["elf_machine"]:
                raise SystemExit(f"verify: manager ELF machine {machine:#x} != {cfg['elf_machine']:#x}")
            for need in (
                "config/privilege",
                "config/resource",
                "ui/config",
                "ui/images/icon-64.png",
                "ui/images/icon-256.png",
            ):
                if need not in im:
                    raise SystemExit(f"verify: app.tgz missing {need}")
            ui_cfg = json.loads(app.extractfile(im["ui/config"]).read().decode("utf-8"))
            entries = ui_cfg.get(".url", {})
            if f"{appname}.Application" not in entries or f"{appname}.Manager" not in entries:
                raise SystemExit("verify: ui/config missing desktop entries")
            expected_gateway = {
                f"{appname}.Application": ("/app/agent2apiopt", "agent2api.sock", True),
                f"{appname}.Manager": ("/app/agent2apiopt/manager", "manager.sock", False),
            }
            for entry_id, entry in entries.items():
                # fnOS/fnpack requires every launcher entry name to be prefixed
                # with manifest.appname.
                if not entry_id.startswith(appname):
                    raise SystemExit(f"verify: ui/config entry {entry_id!r} must start with {appname!r}")
                if entry_id in expected_gateway:
                    prefix, socket, all_users = expected_gateway[entry_id]
                    if entry.get("type") != "iframe":
                        raise SystemExit(f"verify: {entry_id} must use iframe gateway entry")
                    if entry.get("gatewayPrefix") != prefix:
                        raise SystemExit(f"verify: {entry_id} gatewayPrefix mismatch")
                    if entry.get("gatewaySocket") != socket:
                        raise SystemExit(f"verify: {entry_id} gatewaySocket mismatch")
                    if entry.get("url") != prefix:
                        raise SystemExit(f"verify: {entry_id} url mismatch")
                    if bool(entry.get("allUsers")) != all_users:
                        raise SystemExit(f"verify: {entry_id} allUsers mismatch")
                if entry.get("icon", "").find("{0}") >= 0:
                    for size in (64, 256):
                        want = "ui/" + entry["icon"].replace("{0}", str(size))
                        if want not in im:
                            raise SystemExit(f"verify: {entry_id} icon missing: {want}")
    return fields


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--arch", action="append", choices=sorted(ARCHS), help="target arch (repeatable, default amd64)")
    parser.add_argument("--version", default=None, help="override VERSION file")
    parser.add_argument("--skip-tests", action="store_true", help="skip go test before building")
    parser.add_argument("--out-dir", default=DIST_DIR)
    args = parser.parse_args()

    archs = args.arch or ["amd64"]
    version = args.version or read_version()
    if not args.skip_tests:
        run(["go", "test", "-count=1", "./..."], cwd=MANAGER_DIR)

    os.makedirs(BUILD_DIR, exist_ok=True)
    os.makedirs(args.out_dir, exist_ok=True)
    mtime = build_time()

    for arch in archs:
        log(f"=== building Agent2APIOpt {version} for {arch} ({ARCHS[arch]['platform']}) ===")
        app_tgz = stage_app(arch, version, mtime)
        manifest, fpk_bytes = stage_outer(arch, version, app_tgz, mtime)
        out_path = os.path.join(args.out_dir, f"Agent2APIOpt-{version}-{arch}.fpk")
        with open(out_path, "wb") as f:
            f.write(fpk_bytes)
        # Round-trip verification reads the package back from disk.
        fields = verify_fpk(out_path, arch, version)
        sha = hashlib.sha256(open(out_path, "rb").read()).hexdigest()
        log(f"  manifest checksum (app.tgz md5): {fields['checksum']}")
        log(f"  fpk size: {os.path.getsize(out_path):,} bytes")
        log(f"  fpk sha256: {sha}")
        log(f"  output: {out_path}")


if __name__ == "__main__":
    main()
