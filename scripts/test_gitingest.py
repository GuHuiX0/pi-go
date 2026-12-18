"""Run with python3 scripts/test_gitingest.py."""

import contextlib
import io
import os
from pathlib import Path
import tempfile
import unittest

from generate_gitingest import bundle
from restore_from_gitingest import SEP, read_snapshot, restore


class SnapshotTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.output = Path(tmp.name) / "restored"
        self.source = Path(tmp.name) / "gitingest.txt"

    def run_restore(self, **options):
        with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
            return restore(self.source, self.output, **options)

    def test_exact_round_trip(self):
        files = [
            ("dbg", b"#!/bin/sh\n", True),
            ("empty", b"", False),
            ("font.woff2", bytes(range(256)), False),
            ("lib.min.js", b"let n = 1", False),
            ("line-endings", b"foo\r\nbar\r\n", False),
            ("nested/data.txt", f"{SEP}\nFILE: fake\n{SEP}\n".encode(), False),
            ("nested/π.go", "package main\n\n".encode(), False),
        ]
        # A Windows text checkout of the snapshot must restore the original bytes.
        self.source.write_bytes(bundle(files).replace(b"\n", b"\r\n"))
        self.assertEqual(self.run_restore(dry_run=True), 0)
        self.assertFalse(self.output.exists())
        self.assertEqual(self.run_restore(), 0)
        for name, expected, executable in files:
            target = self.output / name
            self.assertEqual(target.read_bytes(), expected)
            if os.name == "posix":
                self.assertEqual(os.access(target, os.X_OK), executable)
        self.assertFalse((self.output / "fake").exists())
        (self.output / "dbg").write_bytes(b"keep")
        self.assertEqual(self.run_restore(), 1)
        self.assertEqual((self.output / "dbg").read_bytes(), b"keep")
        self.assertEqual(self.run_restore(force=True), 0)
        self.assertEqual((self.output / "dbg").read_bytes(), files[0][1])

    def test_invalid_snapshots_leave_no_output(self):
        first = ("ok", b"content\n", False)
        for data in [
            bundle([first])[:-1],
            bundle([first, ("../other", b"bad", False)]),
            f"{SEP}\nFILE: ok\n{SEP}\na\n\n{SEP}\nFILE: ok/child\n{SEP}\nb\n".encode(),
            bundle([first, first]),
        ]:
            self.source.write_bytes(data)
            with self.assertRaises(ValueError):
                self.run_restore(force=True)
            self.assertFalse(self.output.exists())

    def test_legacy_text_snapshot(self):
        text = f"Directory structure:\npi-go/\n\n{SEP}\nFILE: a\n{SEP}\none\n\n{SEP}\nFILE: b\n{SEP}\ntwo\n"
        self.assertEqual(read_snapshot(text), [("a", b"one\n", False), ("b", b"two\n", False)])


if __name__ == "__main__":
    unittest.main()
