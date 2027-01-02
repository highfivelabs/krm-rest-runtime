#!/usr/bin/env python3
# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
"""Tests for krmgen.address_fields and lock_addresses (python3 gen/address_test.py)."""
import json, os, sys, unittest

sys.path.insert(0, os.path.dirname(__file__))
import krmgen  # noqa: E402

KIND = {"group": "g", "kind": "Item", "shape": "crud", "id": {"param": "id"},
        "params": [{"name": "project", "field": "project"}],
        "read": {"query": {"zone": "{zone}", "v": "{current.version}", "p": "{project}"}},
        "delete": {"headers": {"x-region": "{region|zone}"}}}


def crd(props):
    return {"spec": {"group": "g", "names": {"kind": "Item"}, "versions": [{"schema": {"openAPIV3Schema": {"properties": {
        "spec": {"type": "object", "properties": props},
        "status": {"type": "object", "properties": {}}}}}}]}}


class Address(unittest.TestCase):
    def test_fields(self):
        self.assertEqual(krmgen.address_fields(KIND), ["project", "zone"])  # not the delete's own header
        self.assertEqual(krmgen.address_fields(dict(KIND, unread="no read")), ["project", "region", "zone"])
        self.assertEqual(krmgen.address_fields(dict(KIND, sql={})), [])
        self.assertEqual(krmgen.address_fields(dict(KIND, shape="assoc")), ["project"])

    def test_rules(self):
        c = crd({f: {"type": "string"} for f in ("project", "region", "zone")})
        krmgen.lock_addresses([KIND], [c])
        schema = c["spec"]["versions"][0]["schema"]["openAPIV3Schema"]
        self.assertEqual(len(schema["x-kubernetes-validations"]), 2)
        self.assertIn("address", schema["properties"]["status"]["properties"])

    def test_movable(self):
        kind = dict(KIND, params=[dict(KIND["params"][0])])
        c = crd({f: {"type": "string"} for f in ("project", "region", "zone")})
        krmgen.lock_addresses([kind], [c], {"Item": ["project"]})
        self.assertTrue(kind["params"][0]["movable"])
        self.assertEqual(len(c["spec"]["versions"][0]["schema"]["openAPIV3Schema"]["x-kubernetes-validations"]), 1)
        with self.assertRaises(SystemExit):
            krmgen.lock_addresses([kind], [c], {"Item": ["zone"]})

    def test_generated_crd(self):
        """The CRD crdcheck's address_test.go runs the rules of. Write it
        again with WRITE=1."""
        props = {"project": {"type": "string"}, "num": {"type": "integer"}, "cf-region": {"type": "string"},
                 "attributes": {"type": "object", "properties": {"qualifiedName": {"type": "string"}}},
                 "name": {"type": "string"}, "fieldRefs": krmgen.FIELD_REFS}
        kind = {"group": "t.example.hfl.dev", "kind": "Item", "shape": "crud", "id": {"param": "id"}, "read": {},
                "params": [{"name": f"p{i}", "field": f}
                           for i, f in enumerate(("project", "num", "cf-region", "attributes.qualifiedName"))]}
        c = krmgen.crd("t.example.hfl.dev", "Item", "items", "/items", {"tf": []},
                       {"type": "object", "properties": props}, {"shape": "crud", "readiness": "fake"})
        krmgen.lock_addresses([kind], [c])
        got = json.dumps(c, indent=1, sort_keys=True) + "\n"
        path = os.path.join(os.path.dirname(__file__), "..", "crdcheck", "testdata", "address_crd.json")
        if os.environ.get("WRITE"):
            open(path, "w").write(got)
        with open(path) as f:
            self.assertEqual(f.read(), got)


if __name__ == "__main__":
    unittest.main()
