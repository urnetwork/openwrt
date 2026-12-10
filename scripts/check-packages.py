#!/usr/bin/env python3
# SPDX-License-Identifier: MPL-2.0
"""Check a release of URnetwork for OpenWrt before it is published:

    scripts/check-packages.py <dir> <yyyy.m.d>-<code> <goarch>...

<dir> is what scripts/build-release.sh writes. For each CPU family:

- bin/linux/<goarch>/urnetwork is a static Go program for that family (its ELF
  header, no interpreter, and the build settings Go recorded: CGO_ENABLED=0,
  -trimpath, GOARM=7 or softfloat MIPS) and carries the version;
- the feed tarball holds exactly that binary, LICENSE and NOTICE, owned by root;
- every .ipk and .apk of the family's OpenWrt architectures has the metadata
  opkg and apk read (name, version, architecture, the Makefile's
  dependencies, scripts), the files the feed package installs with their modes,
  and that same binary;
- and <dir> holds no other release file.

Then the binary for the Docker host's own CPU family (OPENWRT_SMOKE overrides
the list; "none" skips it) runs `urnetwork version` on OpenWrt's userland, in
an OpenWrt 25.12 rootfs container without network. The .apk files are read
with apk-tools 3 (apk adbdump) in the image make-apk.sh packs with. Needs
Docker and Go.
"""
import gzip
import hashlib
import io
import json
import os
import re
import subprocess
import sys
import tarfile
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parent
MAKEFILE = ROOT / "package" / "urnetwork" / "Makefile"

# OpenWrt 25.12.6 rootfs images, for running the binary on musl userland
SMOKE_IMAGES = {
    "arm64": ("openwrt/rootfs:armsr-armv8-25.12.6@sha256:22f13387da208c0fb4150c41f3ec12e34cc5994a0717a49e50aa9f9ae6cb5e7b", "linux/aarch64_generic"),
    "amd64": ("openwrt/rootfs:x86-64-25.12.6@sha256:14401c04218c2e0da0448f099710ada2460636a92395f353351cc616cf3f67af", "linux/amd64"),
}

# ELF class, data (1 little, 2 big), machine for each GOARCH
ELF = {
    "arm64": (2, 1, 183), "arm": (1, 1, 40), "amd64": (2, 1, 62), "386": (1, 1, 3),
    "mipsle": (1, 1, 8), "mips": (1, 2, 8), "mips64le": (2, 1, 8), "mips64": (2, 2, 8),
}
GO_ENV = {"arm": ("GOARM", "7"), "mips": ("GOMIPS", "softfloat"), "mipsle": ("GOMIPS", "softfloat"),
          "mips64": ("GOMIPS64", "softfloat"), "mips64le": ("GOMIPS64", "softfloat")}

# the package's files, as Package/urnetwork/install lays them out
FILES = {
    "usr/bin/urnetwork": 0o755,
    "etc/init.d/urnetwork": 0o755,
    "etc/config/urnetwork": 0o600,
    "etc/uci-defaults/90-urnetwork": 0o755,
    "lib/upgrade/keep.d/urnetwork": 0o644,
}
APK_FILES = {
    "lib/apk/packages/urnetwork.list": 0o644,
    "lib/apk/packages/urnetwork.conffiles": 0o644,
    "lib/apk/packages/urnetwork.conffiles_static": 0o644,
}
SOURCES = {
    "etc/init.d/urnetwork": "urnetwork.init",
    "etc/config/urnetwork": "urnetwork.config",
    "etc/uci-defaults/90-urnetwork": "urnetwork.uci-defaults",
    "lib/upgrade/keep.d/urnetwork": "urnetwork.keep",
}


class Failure(Exception):
    pass


def check(condition, message):
    if not condition:
        raise Failure(message)


def sha256(data):
    return hashlib.sha256(data).hexdigest()


def openwrt_arches(goarch):
    script = '. "$1"; openwrt_arches "$2"'
    result = subprocess.run(["sh", "-c", script, "sh", str(HERE / "openwrt-arches.sh"), goarch],
                            capture_output=True, text=True)
    check(result.returncode == 0, f"no OpenWrt architectures for GOARCH={goarch}")
    return result.stdout.split()


def makefile_depends():
    text = MAKEFILE.read_text()
    match = re.search(r"^\s*DEPENDS:=(.*)$", text, re.M)
    check(match, "no DEPENDS in the Makefile")
    return ["libc"] + [word[1:] for word in match.group(1).split() if word.startswith("+")]


def check_binary(goarch, path, version):
    data = path.read_bytes()
    check(data[:4] == b"\x7fELF", f"{path} is not an ELF file")
    elf_class, elf_data, machine = ELF[goarch]
    check(data[4] == elf_class and data[5] == elf_data, f"{path} has the wrong ELF class or byte order for {goarch}")
    order = "little" if elf_data == 1 else "big"
    check(int.from_bytes(data[18:20], order) == machine, f"{path} is not built for {goarch}")
    # no PT_INTERP: a static program, which needs no libc on the router
    if elf_class == 2:
        phoff, phentsize, phnum = int.from_bytes(data[32:40], order), int.from_bytes(data[54:56], order), int.from_bytes(data[56:58], order)
    else:
        phoff, phentsize, phnum = int.from_bytes(data[28:32], order), int.from_bytes(data[42:44], order), int.from_bytes(data[44:46], order)
    for i in range(phnum):
        p_type = int.from_bytes(data[phoff + i * phentsize:phoff + i * phentsize + 4], order)
        check(p_type != 3, f"{path} needs a dynamic loader")
    result = subprocess.run(["go", "version", "-m", str(path)], capture_output=True, text=True)
    check(result.returncode == 0, f"go version -m {path}: {result.stderr.strip()}")
    settings = {}
    for line in result.stdout.splitlines():
        fields = line.strip().split("\t")
        if fields[0] == "path":
            check(fields[1] == "github.com/urnetwork/openwrt/cmd/urnetwork", f"{path} is {fields[1]}")
        if fields[0] == "build" and "=" in fields[1]:
            key, value = fields[1].split("=", 1)
            settings[key] = value
    for key, value in {"CGO_ENABLED": "0", "GOOS": "linux", "GOARCH": goarch, "-trimpath": "true"}.items():
        check(settings.get(key) == value, f"{path}: {key} is {settings.get(key)!r}, not {value!r}")
    if goarch in GO_ENV:
        key, value = GO_ENV[goarch]
        check(settings.get(key) == value, f"{path}: {key} is {settings.get(key)!r}, not {value!r}")
    # -trimpath leaves -ldflags out of the build settings; the version the
    # linker set is a string in the binary
    check(version.encode() in data, f"{path} does not carry version {version}")
    return data


def members(archive, label):
    """name -> member, refusing a name the archive holds twice"""
    result = {}
    for member in archive.getmembers():
        name = (member.name[2:] if member.name.startswith("./") else member.name).rstrip("/")
        check(name not in result, f"{label} holds {name} twice")
        result[name] = member
    return result


def check_tarball(path, binary):
    with tarfile.open(path, "r:gz") as archive:
        entries = members(archive, path.name)
        check(sorted(entries) == ["LICENSE", "NOTICE", "urnetwork"], f"{path.name} holds {sorted(entries)}")
        for name, entry in entries.items():
            check(entry.isfile() and entry.uid == 0 and entry.gid == 0, f"{path.name}: {name} is not a file owned by root")
        check(entries["urnetwork"].mode & 0o777 == 0o755, f"{path.name}: urnetwork is not 0755")
        check(archive.extractfile(entries["urnetwork"]).read() == binary, f"{path.name} holds another binary")
        for name in ("LICENSE", "NOTICE"):
            check(archive.extractfile(entries[name]).read() == (ROOT / name).read_bytes(), f"{path.name}: {name} differs")


def check_files(name, files, binary):
    """files: path -> (mode, bytes) of the package's data"""
    for path, mode in FILES.items():
        check(path in files, f"{name} has no /{path}")
        check(files[path][0] == mode, f"{name}: /{path} is {oct(files[path][0])}, not {oct(mode)}")
    check(files["usr/bin/urnetwork"][1] == binary, f"{name} holds another binary")
    for path, source in SOURCES.items():
        check(files[path][1] == (ROOT / "package" / "urnetwork" / "files" / source).read_bytes(), f"{name}: /{path} differs from {source}")


def check_ipk(path, version, arch, depends, binary):
    with tarfile.open(path, "r:gz") as outer:
        entries = members(outer, path.name)
        check(sorted(entries) == ["control.tar.gz", "data.tar.gz", "debian-binary"], f"{path.name} holds {sorted(entries)}")
        check(outer.extractfile(entries["debian-binary"]).read() == b"2.0\n", f"{path.name}: debian-binary is not 2.0")
        with tarfile.open(fileobj=io.BytesIO(outer.extractfile(entries["control.tar.gz"]).read()), mode="r:gz") as control:
            parts = members(control, path.name + " control.tar.gz")
            check(sorted(parts) == ["conffiles", "control", "postinst", "postinst-pkg", "prerm", "prerm-pkg"], f"{path.name}: control holds {sorted(parts)}")
            fields = {}
            for line in control.extractfile(parts["control"]).read().decode().splitlines():
                if line and not line.startswith(" ") and ":" in line:
                    key, value = line.split(":", 1)
                    fields[key] = value.strip()
            check(fields.get("Package") == "urnetwork", f"{path.name}: Package is {fields.get('Package')!r}")
            check(fields.get("Version") == version, f"{path.name}: Version is {fields.get('Version')!r}")
            check(fields.get("Architecture") == arch, f"{path.name}: Architecture is {fields.get('Architecture')!r}")
            check([d.strip() for d in fields.get("Depends", "").split(",")] == depends, f"{path.name}: Depends is {fields.get('Depends')!r}")
            check(control.extractfile(parts["conffiles"]).read() == b"/etc/config/urnetwork\n", f"{path.name}: conffiles differ")
        with tarfile.open(fileobj=io.BytesIO(outer.extractfile(entries["data.tar.gz"]).read()), mode="r:gz") as data:
            files = {name: (entry.mode & 0o7777, data.extractfile(entry).read())
                     for name, entry in members(data, path.name + " data.tar.gz").items() if entry.isfile()}
            check(all(entry.uid == 0 and entry.gid == 0 for entry in data.getmembers()), f"{path.name}: a file is not owned by root")
            check(sorted(files) == sorted(FILES), f"{path.name} holds {sorted(files)}")
            check_files(path.name, files, binary)


def adbdump(paths):
    """apk adbdump --format json of each .apk, by apk-tools 3 in Docker"""
    image = os.environ.get("APK_IMAGE") or re.search(r'^default_image="([^"]+)"', (HERE / "make-apk.sh").read_text(), re.M).group(1)
    script = 'for f in "$@"; do echo "@@@ $f"; apk adbdump --format json --allow-untrusted "/p/$f" || exit 1; done'
    directory = paths[0].parent
    result = subprocess.run(["docker", "run", "--rm", "--network", "none", "-v", f"{directory}:/p:ro", image,
                             "/bin/sh", "-c", script, "sh", *[p.name for p in paths]], capture_output=True, text=True)
    check(result.returncode == 0, f"apk adbdump failed: {result.stderr.strip()}")
    dumps = {}
    for chunk in result.stdout.split("@@@ ")[1:]:
        name, _, body = chunk.partition("\n")
        dumps[name.strip()] = json.loads(body)
    return dumps


def check_apk(name, dump, version, arch, depends, binary):
    info = dump.get("info", {})
    code = version.rsplit("-", 1)
    expected = {"name": "urnetwork", "version": code[0] + "-r" + code[1], "arch": arch, "license": "MPL-2.0",
                "origin": "urnetwork", "url": "https://ur.io", "maintainer": "URnetwork <support@ur.io>"}
    for key, value in expected.items():
        check(info.get(key) == value, f"{name}: {key} is {info.get(key)!r}, not {value!r}")
    check(sorted(info.get("depends", [])) == sorted(depends), f"{name}: depends is {info.get('depends')}")
    scripts = dump.get("scripts", {})
    check(sorted(scripts) == ["post-install", "post-upgrade", "pre-deinstall"], f"{name} has scripts {sorted(scripts)}")
    for kind, default in (("post-install", "default_postinst"), ("post-upgrade", "default_postinst"), ("pre-deinstall", "default_prerm")):
        check(f'export pkgname="urnetwork"\n' in scripts[kind] and f"\n{default}\n" in scripts[kind], f"{name}: {kind} does not run {default}")
    check(scripts["post-upgrade"].startswith("#!/bin/sh\nexport PKG_UPGRADE=1\n"), f"{name}: post-upgrade does not set PKG_UPGRADE")
    files = {}
    for directory in dump.get("paths", []):
        for entry in directory.get("files", []):
            path = (directory["name"] + "/" if directory.get("name") else "") + entry["name"]
            acl = entry.get("acl", {})
            check(acl.get("user") == "root" and acl.get("group") == "root", f"{name}: /{path} is not owned by root")
            files[path] = (acl.get("mode"), entry.get("hash"), entry.get("size"))
    check(sorted(files) == sorted({**FILES, **APK_FILES}), f"{name} holds {sorted(files)}")
    for path, mode in {**FILES, **APK_FILES}.items():
        check(files[path][0] == mode, f"{name}: /{path} is {oct(files[path][0] or 0)}, not {oct(mode)}")
    check(files["usr/bin/urnetwork"][1] == sha256(binary) and files["usr/bin/urnetwork"][2] == len(binary), f"{name} holds another binary")
    for path, source in SOURCES.items():
        check(files[path][1] == sha256((ROOT / "package" / "urnetwork" / "files" / source).read_bytes()), f"{name}: /{path} differs from {source}")


def smoke(directory, goarch, version):
    image, platform = SMOKE_IMAGES[goarch]
    binary = directory / "bin" / "linux" / goarch
    result = subprocess.run(["docker", "run", "--rm", "--network", "none", "--platform", platform,
                             "-v", f"{binary}:/x:ro", image, "/bin/sh", "-c",
                             'grep -q "^DISTRIB_ID=.OpenWrt.$" /etc/openwrt_release && ls /lib/ld-musl-*.so.1 >/dev/null && /x/urnetwork version'],
                            capture_output=True, text=True)
    check(result.returncode == 0 and result.stdout.strip() == version,
          f"urnetwork version on OpenWrt ({goarch}) printed {result.stdout.strip()!r}: {result.stderr.strip()}")


def main(argv):
    if len(argv) < 4:
        print(__doc__, file=sys.stderr)
        return 2
    directory, version, goarches = Path(argv[1]).resolve(), argv[2], argv[3:]
    check(re.fullmatch(r"\d{4}\.\d{1,2}\.\d{1,2}-\d+", version), f"{version} is not <yyyy.m.d>-<code>")
    depends = makefile_depends()
    expected, binaries, apks = set(), {}, []
    for goarch in goarches:
        check(goarch in ELF, f"no OpenWrt build for GOARCH={goarch}")
        binaries[goarch] = check_binary(goarch, directory / "bin" / "linux" / goarch / "urnetwork", version)
        tarball = f"urnetwork-openwrt-{version}-linux-{goarch}.tar.gz"
        check_tarball(directory / tarball, binaries[goarch])
        expected.add(tarball)
        for arch in openwrt_arches(goarch):
            ipk = f"urnetwork_{version}_{arch}.ipk"
            check((directory / ipk).is_file(), f"no {ipk}")
            check_ipk(directory / ipk, version, arch, depends, binaries[goarch])
            apk = f"urnetwork_{version}_{arch}.apk"
            check((directory / apk).is_file(), f"no {apk}")
            apks.append((directory / apk, goarch, arch))
            expected.update((ipk, apk))
    dumps = adbdump([path for path, _, _ in apks])
    for path, goarch, arch in apks:
        check(path.name in dumps, f"apk adbdump read no {path.name}")
        check_apk(path.name, dumps[path.name], version, arch, depends, binaries[goarch])
    found = {p.name for p in directory.iterdir() if p.is_file() and re.match(r"urnetwork[-_]", p.name)}
    check(found == expected, f"unexpected release files {sorted(found - expected)}, missing {sorted(expected - found)}")

    smoke_list = os.environ.get("OPENWRT_SMOKE")
    if smoke_list is None:
        arch = subprocess.run(["docker", "version", "--format", "{{.Server.Arch}}"], capture_output=True, text=True).stdout.strip()
        smoke_list = arch if arch in goarches else ""
    for goarch in smoke_list.split():
        if goarch == "none":
            continue
        check(goarch in SMOKE_IMAGES and goarch in goarches, f"no OpenWrt smoke test for {goarch}")
        smoke(directory, goarch, version)
        print(f"check-packages: urnetwork {version} runs on OpenWrt 25.12 ({goarch})")
    print(f"check-packages: {len(expected)} files for {' '.join(goarches)} are complete and consistent")
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main(sys.argv))
    except Failure as failure:
        print(f"check-packages: {failure}", file=sys.stderr)
        sys.exit(1)
