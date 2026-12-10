#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
"""Tests for krmgen.py's vendor.yaml describe: python3 gen/describe_test.py."""
import os, sys, unittest

sys.path.insert(0, os.path.dirname(__file__))
import krmgen  # noqa: E402


def crd(kind, spec):
    return {"spec": {"names": {"kind": kind}, "versions": [{"schema": {"openAPIV3Schema": {"properties": {"spec": spec}}}}]}}


def spec_of(c):
    return c["spec"]["versions"][0]["schema"]["openAPIV3Schema"]["properties"]["spec"]


class Describe(unittest.TestCase):
    def test_sets_nested_and_list_fields_without_touching_shared_schemas(self):
        shared = {"type": "object", "properties": {"rules": {"type": "array", "items": {
            "type": "object", "properties": {"action": {"type": "string"}}}}}}
        a, b = crd("A", shared), crd("B", shared)
        krmgen.set_describe([a, b], {"A": {"spec": "the rules", "spec.rules[].action": "what to do"}})
        self.assertEqual(spec_of(a)["description"], "the rules")
        self.assertEqual(spec_of(a)["properties"]["rules"]["items"]["properties"]["action"]["description"], "what to do")
        self.assertNotIn("description", str(spec_of(b)))

    def test_refuses_unknown_kind_path_and_root(self):
        for describe in ({"C": {"spec": "x"}}, {"A": {"spec.nope": "x"}}, {"A": {"status": "x"}}):
            with self.assertRaises(SystemExit):
                krmgen.set_describe([crd("A", {"type": "object"})], describe)


if __name__ == "__main__":
    unittest.main()
