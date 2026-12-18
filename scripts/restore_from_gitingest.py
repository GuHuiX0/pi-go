#!/usr/bin/env python3
"""Restore a project directory tree from a gitingest.txt bundle.

Usage:
    python scripts/restore_from_gitingest.py gitingest.txt -o ./restored-pi-go
    python scripts/restore_from_gitingest.py --input gitingest.txt --output ./out --force
    python scripts/restore_from_gitingest.py gitingest.txt --dry-run
"""

from __future__ import annotations

import argparse
import base64
import hashlib
import json
import pathlib
import sys
from typing import List, Tuple

SEP = "=" * 48
FILE_PREFIX = "FILE: "
SNAPSHOT = "pi-go snapshot v1 sha256: "


def parse_gitingest(text: str, *, exact: bool = False) -> List[Tuple[str, str]]:
    """Parse gitingest content into a list of (relative_posix_path, content) tuples."""
    lines = text.splitlines(keepends=True)
    headers: List[Tuple[int, str]] = []

    i = 0
    total = len(lines)
    while i + 2 < total:
        if (
            lines[i].rstrip("\r\n") == SEP
            and lines[i + 1].startswith(FILE_PREFIX)
            and lines[i + 2].rstrip("\r\n") == SEP
        ):
            rel = lines[i + 1][len(FILE_PREFIX) :].strip()
            if rel:
                headers.append((i, rel))
                i += 3
                continue
        i += 1

    entries: List[Tuple[str, str]] = []
    for idx, (hdr_line, rel) in enumerate(headers):
        body_start = hdr_line + 3
        body_end = headers[idx + 1][0] if idx + 1 < len(headers) else total
        body = "".join(lines[body_start:body_end])

        # Strip the single blank separator line inserted between consecutive file blocks.
        if idx + 1 < len(headers):
            if exact:
                # New snapshots insert exactly one LF between blocks, even
                # when a source file itself has no final newline.
                body = body.removesuffix("\n")
            elif body.endswith("\r\n\r\n"):
                body = body[:-2]
            elif body.endswith("\n\n"):
                body = body[:-1]
            elif body == "\r\n" or body == "\n":
                body = ""

        entries.append((rel, body))
    return entries


def read_snapshot(text: str):
    """Validate the full payload before restoring. Also accept legacy text-only bundles."""
    _, _, after_tree = text.partition("\n\n")
    header, _, payload = after_tree.partition("\n")
    if not header.startswith("pi-go snapshot "):
        return [(name, body.encode("utf-8"), False) for name, body in parse_gitingest(text)]
    if not header.startswith(SNAPSHOT):
        raise ValueError("unsupported pi-go snapshot version")
    if hashlib.sha256(payload.encode("utf-8")).hexdigest() != header[len(SNAPSHOT):]:
        raise ValueError("snapshot checksum mismatch, download the original gitingest.txt again")

    manifest, _, content = payload.partition("\n\n")
    metadata = json.loads(manifest)
    encoded = set(metadata["base64"])
    executables = set(metadata["executable"])
    entries = []
    for name, body in parse_gitingest(content, exact=True):
        if name in encoded:
            data = base64.b64decode(body.replace("\n", ""), validate=True)
        else:
            data = body.encode("utf-8")
        entries.append((name, data, name in executables))
    if (encoded | executables) - {name for name, _, _ in entries}:
        raise ValueError("snapshot metadata refers to missing files")
    return entries


def safe_target_path(root: pathlib.Path, rel_path: str) -> pathlib.Path:
    """Resolve rel_path under root while rejecting traversal or absolute paths."""
    normalized = rel_path.replace("\\", "/").strip()
    if not normalized or "\x00" in normalized:
        raise ValueError(f"invalid empty or NUL path: {rel_path!r}")
    if normalized.startswith("/") or (len(normalized) >= 2 and normalized[1] == ":"):
        raise ValueError(f"refusing absolute path: {rel_path!r}")

    parts = [p for p in normalized.split("/") if p not in ("", ".")]
    if not parts or any(p == ".." for p in parts):
        raise ValueError(f"refusing path traversal: {rel_path!r}")

    root_resolved = root.resolve()
    target = root_resolved
    for part in parts:
        target = target / part
        if target.is_symlink():
            raise ValueError(f"refusing to restore through a symlink: {rel_path!r}")
    target = target.resolve()
    try:
        target.relative_to(root_resolved)
    except ValueError as exc:
        raise ValueError(f"path escapes output directory: {rel_path!r}") from exc
    return target


def restore(
    input_path: pathlib.Path,
    output_dir: pathlib.Path,
    *,
    force: bool = False,
    dry_run: bool = False,
) -> int:
    raw = input_path.read_text(encoding="utf-8")
    entries = read_snapshot(raw)
    if not entries:
        print(f"error: no file blocks found in {input_path}", file=sys.stderr)
        return 1

    # Validate all paths and check collisions before writing anything.
    resolved_entries = []
    existing: List[pathlib.Path] = []
    seen_targets = set()

    for rel, content, executable in entries:
        target = safe_target_path(output_dir, rel)
        if target in seen_targets:
            raise ValueError(f"duplicate entry in bundle for {rel}")
        seen_targets.add(target)
        if target.exists():
            if not target.is_file():
                raise ValueError(f"target is not a regular file: {rel}")
            existing.append(target)
        resolved_entries.append((rel, target, content, executable))

    for target in seen_targets:
        for parent in target.parents:
            if parent in seen_targets or (parent.exists() and not parent.is_dir()):
                raise ValueError(f"file conflicts with directory: {parent}")

    if existing and not force and not dry_run:
        sample = ", ".join(str(p.relative_to(output_dir.resolve())) for p in existing[:5])
        more = f" (+{len(existing) - 5} more)" if len(existing) > 5 else ""
        print(
            f"error: {len(existing)} target file(s) already exist ({sample}{more}). "
            "Pass --force to overwrite or choose an empty --output directory.",
            file=sys.stderr,
        )
        return 1

    for rel, target, content, executable in resolved_entries:
        if dry_run:
            print(f"[dry-run] {rel} ({len(content)} bytes)")
            continue
        target.parent.mkdir(parents=True, exist_ok=True)
        with target.open("wb" if force else "xb") as f:
            f.write(content)
        if executable:
            mode = target.stat().st_mode
            target.chmod(mode | ((mode & 0o444) >> 2))

    action = "Would restore" if dry_run else "Restored"
    print(f"{action} {len(resolved_entries)} file(s) from {input_path} -> {output_dir}")
    return 0


def main(argv: List[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        description="Restore a project directory tree from a gitingest.txt file."
    )
    parser.add_argument(
        "positional_input",
        nargs="?",
        help="Path to gitingest.txt (default: ./gitingest.txt)",
    )
    parser.add_argument(
        "-i",
        "--input",
        dest="opt_input",
        help="Path to gitingest.txt (overrides positional argument)",
    )
    parser.add_argument(
        "-o",
        "--output",
        default="restored-pi-go",
        help="Target directory to write restored files into (default: ./restored-pi-go)",
    )
    parser.add_argument(
        "-f",
        "--force",
        action="store_true",
        help="Overwrite existing files in the output directory",
    )
    parser.add_argument(
        "-n",
        "--dry-run",
        action="store_true",
        help="List files that would be restored without writing to disk",
    )
    args = parser.parse_args(argv)

    input_file = pathlib.Path(args.opt_input or args.positional_input or "gitingest.txt")
    if not input_file.is_file():
        print(f"error: input file not found: {input_file}", file=sys.stderr)
        return 1

    try:
        return restore(
            input_file,
            pathlib.Path(args.output),
            force=args.force,
            dry_run=args.dry_run,
        )
    except (ValueError, OSError) as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
