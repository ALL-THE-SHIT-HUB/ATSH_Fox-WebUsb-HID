"""Per-user native messaging installer shared by the POSIX wrappers."""
from __future__ import annotations

import hashlib
import json
import os
import shutil
import stat
import sys
import tempfile
from contextlib import contextmanager
from pathlib import Path

EXTENSION_ID = "fox-webusb@all-the-shit-hub.github"
HOST_NAME = "fox-webusb-host"
MANIFEST_NAME = "fox_webusb.json"
OWNER_NAME = ".fox-webusb-owner.json"


def fail(message: str) -> None:
    raise RuntimeError(message)


def is_file(path: Path) -> bool:
    try:
        mode = path.lstat().st_mode
    except FileNotFoundError:
        return False
    if not stat.S_ISREG(mode):
        fail(f"not a regular file: {path}")
    return True


def check_directory(path: Path, home: Path) -> None:
    relative = path.relative_to(home)
    for relative_directory in reversed((relative, *relative.parents)):
        if relative_directory == Path("."):
            continue
        directory = home / relative_directory
        try:
            mode = directory.lstat().st_mode
        except FileNotFoundError:
            break
        if not stat.S_ISDIR(mode):
            fail(f"not a directory: {directory}")


def paths(platform: str, home: Path) -> tuple[Path, Path]:
    if platform == "linux":
        return (
            home / ".local" / "lib" / "fox-webusb" / HOST_NAME,
            home / ".mozilla" / "native-messaging-hosts" / MANIFEST_NAME,
        )
    if platform == "macos":
        support = home / "Library" / "Application Support"
        return (
            support / "FoxWebUSB" / HOST_NAME,
            support / "Mozilla" / "NativeMessagingHosts" / MANIFEST_NAME,
        )
    fail(f"unsupported platform: {platform}")


def manifest(host: Path) -> dict[str, object]:
    return {
        "name": "fox_webusb",
        "description": "Fox WebUSB native host",
        "path": str(host),
        "type": "stdio",
        "allowed_extensions": [EXTENSION_ID],
    }


def unique_members(items: list[tuple[str, object]]) -> dict[str, object]:
    result = dict(items)
    if len(result) != len(items):
        fail("duplicate JSON member in existing registration")
    return result


def read_json(path: Path) -> object:
    with path.open("r", encoding="utf-8") as stream:
        return json.load(stream, object_pairs_hook=unique_members)


def digest(path: Path) -> str:
    checksum = hashlib.sha256()
    with path.open("rb") as stream:
        for chunk in iter(lambda: stream.read(65536), b""):
            checksum.update(chunk)
    return checksum.hexdigest()


def ownership(host: Path, registration: Path, marker: Path) -> set[Path]:
    if not is_file(marker):
        return set()
    recorded = read_json(marker)
    if (
        not isinstance(recorded, dict)
        or recorded.keys() != {"host", "manifest", "sha256"}
        or recorded["host"] != str(host)
        or recorded["manifest"] != str(registration)
        or not isinstance(recorded["sha256"], str)
        or len(recorded["sha256"]) != 64
        or any(char not in "0123456789abcdef" for char in recorded["sha256"])
    ):
        fail(f"existing ownership marker conflicts: {marker}")
    existing = {marker}
    if is_file(host):
        if digest(host) != recorded["sha256"]:
            fail(f"existing host conflicts: {host}")
        existing.add(host)
    if is_file(registration):
        if read_json(registration) != manifest(host):
            fail(f"existing native host registration conflicts: {registration}")
        existing.add(registration)
    return existing


def discard(paths_to_remove) -> None:
    for path in paths_to_remove:
        try:
            path.unlink(missing_ok=True)
        except OSError as error:
            print(f"fox-webusb installer: could not remove temporary file: {error}", file=sys.stderr)


@contextmanager
def temp_files():
    remaining: list[Path] = []

    def allocate(destination: Path) -> tuple[int, Path]:
        fd, name = tempfile.mkstemp(prefix=".fox-webusb-", dir=destination.parent)
        path = Path(name)
        remaining.append(path)
        return fd, path

    def keep(path: Path) -> None:
        remaining.remove(path)

    try:
        yield allocate, keep
    finally:
        discard(remaining)


def stage(destination: Path, mode: int, allocate, *, source: Path | None = None, data=None) -> Path:
    fd, path = allocate(destination)
    with os.fdopen(fd, "wb") as stream:
        if source is not None:
            with source.open("rb") as binary:
                shutil.copyfileobj(binary, stream)
        else:
            stream.write((json.dumps(data, ensure_ascii=True, separators=(",", ":")) + "\n").encode("utf-8"))
        os.chmod(path, mode)
        stream.flush()
        os.fsync(stream.fileno())
    return path


def backup_path(destination: Path, allocate) -> Path:
    fd, path = allocate(destination)
    os.close(fd)
    return path


def restore(replaced: list[tuple[Path, Path | None]], keep) -> None:
    errors = []
    for destination, backup in reversed(replaced):
        try:
            if backup is None:
                destination.unlink()
            else:
                os.replace(backup, destination)
        except OSError as error:
            if backup is not None:
                keep(backup)
            errors.append(str(error) if backup is None else f"{error} (backup: {backup})")
    if errors:
        fail("rollback failed: " + "; ".join(errors))


def install(source: Path, host: Path, registration: Path, marker: Path) -> None:
    existing = ownership(host, registration, marker)
    if not existing and (is_file(host) or is_file(registration)):
        fail("existing host or native messaging registration is not owned by this installer")
    host.parent.mkdir(parents=True, exist_ok=True)
    registration.parent.mkdir(parents=True, exist_ok=True)
    with temp_files() as (allocate, keep):
        binary = stage(host, 0o755, allocate, source=source)
        staged = (
            (host, binary),
            (marker, stage(marker, 0o600, allocate, data={
                "host": str(host), "manifest": str(registration), "sha256": digest(binary),
            })),
            (registration, stage(registration, 0o600, allocate, data=manifest(host))),
        )
        replaced = []
        try:
            for destination, path in staged:
                if destination not in existing:
                    os.link(path, destination)
                    replaced.append((destination, None))
                else:
                    backup = backup_path(destination, allocate)
                    backup.unlink()
                    os.link(destination, backup)
                    os.replace(path, destination)
                    replaced.append((destination, backup))
        except BaseException:
            restore(replaced, keep)
            raise


def uninstall(host: Path, registration: Path, marker: Path) -> None:
    existing = ownership(host, registration, marker)
    with temp_files() as (allocate, keep):
        removed = []
        try:
            for destination in (registration, host, marker):
                if destination in existing:
                    backup = backup_path(destination, allocate)
                    os.replace(destination, backup)
                    removed.append((destination, backup))
        except BaseException:
            restore(removed, keep)
            raise


def main(argv: list[str]) -> int:
    if len(argv) < 3 or argv[1] not in {"install", "uninstall"}:
        print("usage: posix_installer.py install|uninstall linux|macos [absolute-host-binary]", file=sys.stderr)
        return 2
    action, platform = argv[1], argv[2]
    try:
        if hasattr(os, "geteuid") and os.geteuid() == 0:
            fail("run this installer as an ordinary user, not root")
        home = Path.home()
        if not home.is_absolute():
            fail("home directory must have an absolute path")
        host, registration = paths(platform, home)
        marker = host.parent / OWNER_NAME
        check_directory(host.parent, home)
        check_directory(registration.parent, home)
        if action == "install":
            if len(argv) != 4:
                fail("install requires an absolute host binary")
            source = Path(argv[3])
            if not source.is_absolute() or not is_file(source):
                fail("host binary must be an absolute path to a regular file")
            install(source, host, registration, marker)
        else:
            if len(argv) != 3:
                fail("uninstall takes no additional arguments")
            uninstall(host, registration, marker)
    except (OSError, RuntimeError, ValueError) as error:
        print(f"fox-webusb installer: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv))
