#!/usr/bin/env python3
# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
"""No vendor description or summary survives into the generator."""
import os
import tempfile
import unittest

import factsonly
import krmgen


class FactsOnly(unittest.TestCase):
    def test_spec_text_is_dropped_and_a_field_of_that_name_stays(self):
        doc = {"paths": {"/a": {"get": {"summary": "S", "description": "D"}}},
               "components": {"schemas": {"A": {"type": "object", "description": "D", "properties": {
                   "description": {"type": "string", "description": "D", "example": "Their words"}, "summary": {"type": "string"}}}}}}
        got = krmgen.strip_prose(doc)
        self.assertEqual(got["paths"]["/a"]["get"], {})
        self.assertEqual(got["components"]["schemas"]["A"], {"type": "object", "properties": {
            "description": {"type": "string"}, "summary": {"type": "string"}}})

    def test_a_source_keeps_its_sample_values(self):
        got = factsonly.drop_desc({"kind": "A", "description": "Their words",
                                   "fields": {"value": {"type": "string", "description": "Their words"}},
                                   "variables": {"name": "name", "description": "description"},
                                   "sample": {"spec": {"description": "our value"}}})
        self.assertEqual(got, {"kind": "A", "fields": {"value": {"type": "string"}},
                               "variables": {"name": "name", "description": "description"},
                               "sample": {"spec": {"description": "our value"}}})

    def test_check_fails_on_any_text_and_passes_once_purged(self):
        with tempfile.TemporaryDirectory() as root:
            os.makedirs(os.path.join(root, "hack/gen/kinds"))
            path = os.path.join(root, "hack/gen/kinds/a.yaml")
            with open(path, "w") as fh:
                fh.write("kind: A\n# ours\nfields:\n  name: {type: string, description: Two words.}\n")
            self.assertEqual(run(root, "--check"), 1)
            self.assertEqual(run(root), 0)
            self.assertEqual(run(root, "--check"), 0)
            with open(path) as fh:
                self.assertEqual(fh.read(), "kind: A\n# ours\nfields:\n  name: {type: string}\n")


def run(*args):
    import contextlib
    import io
    import sys
    old, factsonly.CHECK = sys.argv, False
    sys.argv = ["factsonly.py", *args]
    try:
        with contextlib.redirect_stdout(io.StringIO()):
            factsonly.main()
    except SystemExit as e:
        return e.code
    finally:
        sys.argv = old


if __name__ == "__main__":
    unittest.main()
