#!/usr/bin/env python3
# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
"""Tests for specpin (python3 gen/specpin_test.py): no network."""
import os, sys, tempfile, unittest

sys.path.insert(0, os.path.dirname(__file__))
import specpin  # noqa: E402

BODY = b"openapi: 3.1.0\n"
URL = "https://api.example.com/openapi.yaml"


class SpecPin(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.spec = {"file": "specs/example.yaml", "url": URL, "sha256": specpin.digest(BODY)}
        self.served = BODY
        self.calls = 0
        real = specpin.download
        self.addCleanup(setattr, specpin, "download", real)
        specpin.download = self.download

    def download(self, url):
        self.calls += 1
        return self.served

    def read(self):
        with open(os.path.join(self.dir.name, self.spec["file"]), "rb") as f:
            return f.read()

    def test_pins(self):
        commit = "a" * 40
        for spec, want in (
            ({"url": URL, "sha256": "0" * 64}, "sha256"),
            ({"url": f"https://raw.example.com/o/r/{commit}/openapi.json"}, "commit"),
            ({"url": f"https://example.com/o/r/tree/{commit}"}, "commit"),
            ({"file": "supplement/x.yaml"}, "file"),
            ({"url": URL}, None),
        ):
            self.assertEqual(specpin.pin(spec), want, spec)

    def test_fetch_once_then_keep(self):
        specpin.fetch(self.spec, self.dir.name)
        specpin.fetch(self.spec, self.dir.name)
        self.assertEqual((self.read(), self.calls), (BODY, 1))
        specpin.check(self.spec, self.dir.name)

    def test_changed_upstream_is_refused_and_not_written(self):
        self.served = BODY + b"info: {}\n"
        with self.assertRaisesRegex(SystemExit, specpin.digest(self.served)):
            specpin.fetch(self.spec, self.dir.name)
        self.assertFalse(os.path.exists(os.path.join(self.dir.name, self.spec["file"])))

    def test_edited_file_is_refused_then_fetched_again(self):
        specpin.fetch(self.spec, self.dir.name)
        with open(os.path.join(self.dir.name, self.spec["file"]), "ab") as f:
            f.write(b"x: 1\n")
        with self.assertRaisesRegex(SystemExit, "is not the pinned spec"):
            specpin.check(self.spec, self.dir.name)
        specpin.fetch(self.spec, self.dir.name)
        self.assertEqual(self.read(), BODY)

    def test_refused(self):
        for spec, why in (
            ({"file": "specs/x.json", "url": URL}, "is not pinned"),
            ({"file": "specs/x.json", "url": URL, "sha256": "abc"}, "64 lowercase hex"),
        ):
            with self.assertRaisesRegex(SystemExit, why):
                specpin.check(spec, self.dir.name)
        with self.assertRaisesRegex(SystemExit, "needs an https url"):
            specpin.fetch({"file": "specs/x.json", "sha256": "0" * 64}, self.dir.name)


if __name__ == "__main__":
    unittest.main()
