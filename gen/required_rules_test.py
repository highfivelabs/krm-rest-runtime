#!/usr/bin/env python3
# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
"""Tests for krmgen.required_rules (python3 gen/required_rules_test.py)."""
import os, sys, unittest

sys.path.insert(0, os.path.dirname(__file__))
import krmgen  # noqa: E402


class RequiredRules(unittest.TestCase):
    def test_top_level(self):
        props = {"name": {"type": "string"}, "widgetID": {"type": "string"}, "free": {}}
        rules, plain = krmgen.required_rules(["free", "name", "widgetID"], {"widgetID"}, props)
        self.assertEqual(plain, ["free"])
        self.assertEqual([r["rule"] for r in rules], [
            "has(self.name) || (has(self.fieldRefs) && 'name' in self.fieldRefs) || (has(self.secretRefs) && 'name' in self.secretRefs)",
            "has(self.widgetID) || (has(self.fieldRefs) && 'widgetID' in self.fieldRefs)",
        ])

    def test_nested_id_may_come_from_a_dotted_key(self):
        scope = {"type": "object", "required": ["type", "workspace_id", "tags", "a.b_id", "paid"], "properties": {
            "type": {"type": "string"}, "workspace_id": {"type": "string"}, "paid": {"type": "boolean"},
            "tags": {"type": "array", "items": {"type": "string"}}, "a.b_id": {"type": "string"}}}
        props = {"scope": scope}
        rules, plain = krmgen.required_rules([], set(), props)
        self.assertEqual(plain, [])
        self.assertEqual(rules, [
            {"rule": "!has(self.scope) || has(self.scope.workspace_id) || (has(self.fieldRefs) && 'scope.workspace_id' in self.fieldRefs)",
             "message": "spec.scope.workspace_id is required (or set it from spec.fieldRefs.scope.workspace_id)"},
        ])
        # Not an ID, a list, or a name CEL cannot write stays plainly required.
        self.assertEqual(props["scope"]["required"], ["type", "tags", "a.b_id", "paid"])
        self.assertEqual(scope["required"], ["type", "workspace_id", "tags", "a.b_id", "paid"], "the shared schema was changed")

    def test_id_names(self):
        for n, want in (("id", True), ("workspace_id", True), ("serviceAccountId", True), ("zoneID", True),
                        ("valid", False), ("paid", False), ("type", False), ("Id", False)):
            self.assertEqual(bool(krmgen.ID_NAME.search(n)), want, n)

    def test_nested_all_moved_drops_required(self):
        props = {"target": {"type": "object", "required": ["id"], "properties": {"id": {"type": "string"}}},
                 "fieldRefs": krmgen.FIELD_REFS}
        rules, _ = krmgen.required_rules([], set(), props)
        self.assertEqual(len(rules), 1)
        self.assertNotIn("required", props["target"])
        self.assertIn("required", krmgen.FIELD_REFS["additionalProperties"])


if __name__ == "__main__":
    unittest.main()
