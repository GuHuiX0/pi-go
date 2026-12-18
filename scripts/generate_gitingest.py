#!/usr/bin/env python3
"""Generate the pi-go source snapshot from the Git index, without reading untracked files."""

import argparse
import base64
import hashlib
import json
from pathlib import Path
import subprocess
import sys

from restore_from_gitingest import FILE_PREFIX, SEP, SNAPSHOT

ROOT = Path(__file__).resolve().parents[1]


def tracked_files():
    """Read staged bytes and modes, independent of checkout line endings or permissions."""
    index = subprocess.check_output(["git", "ls-files", "--stage", "-z"], cwd=ROOT)
    for entry in index.split(b"\0"):
        if not entry:
            continue
        meta, name = entry.decode("utf-8").split("\t", 1)
        mode, oid, stage = meta.split()
        if name == "gitingest.txt" or name.startswith("patches/"):
            continue
        if stage != "0" or mode not in ("100644", "100755"):
            raise ValueError(f"unsupported index entry for {name!r}")
        if name.strip() != name or len(name.splitlines()) != 1 or "\\" in name:
            raise ValueError(f"unsupported snapshot path: {name!r}")
        data = subprocess.check_output(["git", "cat-file", "blob", oid], cwd=ROOT)
        yield name, data, mode == "100755"


def tree_lines(tree, prefix=""):
    names = sorted(tree, key=lambda name: (tree[name] is None, name))
    for index, name in enumerate(names):
        last = index == len(names) - 1
        child = tree[name]
        yield prefix + ("└── " if last else "├── ") + name + ("" if child is None else "/")
        if child is not None:
            yield from tree_lines(child, prefix + ("    " if last else "│   "))


def bundle(files):
    tree, blocks = {}, []
    metadata = {"base64": [], "executable": []}
    for path, data, executable in files:
        node = tree
        *dirs, name = path.split("/")
        for part in dirs:
            node = node.setdefault(part, {})
        node[name] = None
        if executable:
            metadata["executable"].append(path)

        # Keep source in ordinary FILE blocks. Encode binary data, CRLF and
        # literal block delimiters so the standalone reader can restore bytes exactly.
        try:
            text = data.decode("utf-8")
        except UnicodeDecodeError:
            text = None
        encoded = text is None or "\0" in text or "\r" in text or SEP in text.splitlines()
        if encoded:
            metadata["base64"].append(path)
            text = base64.encodebytes(data).decode("ascii")
        order = 2 if encoded else 1 if path.endswith(".min.js") or path == "go.sum" else 0
        blocks.append((order, path, f"{SEP}\n{FILE_PREFIX}{path}\n{SEP}\n{text}"))

    tree_text = "\n".join(tree_lines({"pi-go": tree}))
    content = "\n".join(block for _, _, block in sorted(blocks))
    payload = json.dumps(metadata, sort_keys=True) + "\n\n" + content
    digest = hashlib.sha256(payload.encode("utf-8")).hexdigest()
    return f"Directory structure:\n{tree_text}\n\n{SNAPSHOT}{digest}\n{payload}".encode("utf-8")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--check", action="store_true", help="Fail if gitingest.txt is stale")
    args = parser.parse_args()
    target = ROOT / "gitingest.txt"
    data = bundle(tracked_files())
    if args.check:
        if not target.is_file() or target.read_bytes().replace(b"\r\n", b"\n") != data:
            print("gitingest.txt is out of date", file=sys.stderr)
            return 1
        print("gitingest.txt matches the Git index")
    else:
        target.write_bytes(data)
        print(f"Generated {target} ({len(data):,} bytes)")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
