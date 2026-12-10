#!/usr/bin/env python3
# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
"""factsonly.py: make a vendor repo's generator inputs facts only.

  factsonly.py CHECKOUT [--check]

--check changes nothing: it lists what a purge would remove and exits 1 if
anything (CI runs it so).

No description or summary text from a vendor's API specification, or from the
Terraform provider's docs or source, is kept in a repository, whatever its
license (HFL-1167). CRD descriptions come from facts only: names, types,
formats, enums and defaults, which the generator words itself.

In CHECKOUT (a working tree, edited in place):
  - hack/gen/terraform-docs.json is deleted;
  - hack/gen/terraform-schema.json and every JSON file in hack/gen/anthropic
    lose every "description", "description_kind" and "deprecation_message";
  - the hand-written inputs (hack/gen/kinds, hack/gen/supplement,
    hack/gen/sql, hack/gen/graphql, hack/handwritten, hack/gen/vendor.yaml)
    lose every `description:` and `summary:` that documents a schema; one
    under a data key (a sample object's own field) is a value and stays, as is
    a single word (a name a call maps to);
  - in the same inputs, a comment block that names the Terraform provider's
    source (terraform-provider-..., pkg/sdk, pkg/resources) goes.
Each edited YAML file must load to the same data as before minus the
removed text; otherwise it is written back from its data. Python and other
inputs are only reported. Prints a summary; exit 1 if any file needs a hand
edit.
"""
import json
import os
import textwrap
import re
import sys

import yaml

INPUT_DIRS = ("hack/gen/kinds", "hack/gen/supplement", "hack/gen/sql", "hack/gen/graphql", "hack/handwritten")
PROSE = ("description", "summary")
INPUT_FILES = ("hack/gen/vendor.yaml",)
# Non-YAML inputs read by hand: their descriptions are our own words.
REVIEWED = {"hack/handwritten/merge.py", "hack/gen/supplement/apps.py"}
CITES = re.compile(r"terraform-provider-|pkg/sdk/|pkg/resources/|registry\.terraform\.io")


CHECK = False


def strip_schema(path):
    with open(path) as fh:
        doc = json.load(fh)
    n = 0

    def walk(x):
        nonlocal n
        if isinstance(x, dict):
            for k in ("description", "description_kind", "deprecation_message"):
                if k in x:
                    del x[k]
                    n += 1
            for v in x.values():
                walk(v)
        elif isinstance(x, list):
            for v in x:
                walk(v)

    walk(doc)
    if n and not CHECK:
        with open(path, "w") as fh:
            json.dump(doc, fh, indent=1, sort_keys=True)
            fh.write("\n")
    return n


def norm(x):
    """None and {} alike: dropping a mapping's only key leaves null."""
    if isinstance(x, dict):
        return {k: norm(v) for k, v in x.items()} or None
    if isinstance(x, list):
        return [norm(v) for v in x]
    return x


def count_desc(x):
    if isinstance(x, dict):
        return sum(1 for k, v in x.items() if k in PROSE and isinstance(v, str)) + sum(count_desc(v) for v in x.values())
    if isinstance(x, list):
        return sum(count_desc(v) for v in x)
    return 0


# A description is documentation only beside one of these keys (a schema, a
# field, a kind, an operation or a parameter), and only when it is prose: a
# string with no space is a name a call or a column maps to. Below a data key
# it is a value the reconciler sends or expects (a sample object's own
# description field, a GraphQL variable, a SQL clause), and stays.
SCHEMA_KEYS = {"type", "properties", "items", "enum", "format", "$ref", "allOf", "oneOf", "anyOf",
               "required", "readOnly", "writeOnly", "nullable", "additionalProperties", "pattern",
               "minimum", "maximum", "minLength", "maxLength", "operationId", "summary", "parameters",
               "responses", "requestBody", "in", "kind", "shape", "fields", "plural", "content",
               "schema", "x-kubernetes-preserve-unknown-fields"}
DATA_KEYS = {"sample", "samples", "example", "examples", "x-example", "default", "value", "values",
             "body", "match", "spec", "const", "variables", "columns", "listColumns", "alter", "unset",
             "add", "remove"}


# Keys whose values map names to field schemas: what sits under one of them is
# a field's definition, whatever the field is called (a field named "value"
# or "default" is still a field). extraFields nests one level more (path, then
# field name).
NAME_KEYS = {"fields", "properties", "params", "schemas", "definitions", "patternProperties", "extraFields", "responses"}


def _walk(data, doc, schema, names, found):
    """data without its documentation text, adding each removed string to
    found. doc: not inside data; schema: this dict is a field definition;
    names: this dict maps names to definitions, so its keys are names and not
    documentation."""
    if isinstance(data, list):
        return [_walk(v, doc, schema, False, found) for v in data]
    if not isinstance(data, dict):
        return data
    is_doc = doc and not names and (schema or bool(SCHEMA_KEYS.intersection(data)))
    out = {}
    for k, v in data.items():
        if is_doc and k in PROSE and isinstance(v, str) and (len(v.split()) > 1 or v.endswith(".")):
            found.append(v)
            continue
        if names:
            out[k] = _walk(v, doc, True, k == "extraFields", found)
        elif k == "extraFields" and isinstance(v, dict):  # path, then field name
            out[k] = {path: _walk(flds, doc, False, True, found) for path, flds in v.items()}
        elif k in NAME_KEYS:
            out[k] = _walk(v, doc, False, True, found)
        else:
            out[k] = _walk(v, doc and k not in DATA_KEYS, False, False, found)
    return out


def drop_desc(data):
    """data minus its documentation text."""
    return _walk(data, True, False, False, [])


def removable(data):
    """The strings drop_desc removes."""
    found = []
    _walk(data, True, False, False, found)
    return set(found)


FLOW = re.compile(r''',\s*description:\s*("(?:[^"\\]|\\.)*"|'(?:[^']|'')*'|[^,}\n]*)''')
FLOW_FIRST = re.compile(r'''\{\s*description:\s*("(?:[^"\\]|\\.)*"|'(?:[^']|'')*'|[^,}\n]*)\s*,\s*''')
BLOCK = re.compile(r"^(\s*)(description|summary):(.*)$")


def scalar(s):
    try:
        v = yaml.safe_load("x: " + s)
        return v["x"] if isinstance(v, dict) else None
    except yaml.YAMLError:
        return None


def edit_yaml(text, keep):
    lines = text.split("\n")
    out = []
    i = 0
    removed = 0
    while i < len(lines):
        ln = lines[i]
        m = BLOCK.match(ln)
        if m and not ln.lstrip().startswith("- "):
            ind = len(m.group(1))
            j = i + 1
            # The value continues on lines indented deeper (folded, literal or plain multi-line).
            while j < len(lines) and (lines[j].strip() == "" or len(lines[j]) - len(lines[j].lstrip()) > ind):
                if lines[j].strip() == "" and (j + 1 >= len(lines) or len(lines[j + 1]) - len(lines[j + 1].lstrip()) <= ind):
                    break
                j += 1
            block = "\n".join(lines[i:j])
            try:
                v = yaml.safe_load(textwrap.dedent(block))
            except yaml.YAMLError:
                v = None
            val = v.get(m.group(2)) if isinstance(v, dict) else None
            if isinstance(val, str) and not keep(val):
                removed += 1
                i = j
                continue
        if ("description:" in ln or "summary:" in ln) and "{" in ln:
            def sub(mm, first=False):
                nonlocal removed
                val = scalar(mm.group(1))
                if isinstance(val, str) and not keep(val):
                    removed += 1
                    return "{" if first else ""
                return mm.group(0)
            ln = FLOW.sub(sub, ln)
            ln = FLOW_FIRST.sub(lambda mm: sub(mm, True), ln)
        out.append(ln)
        i += 1
    return "\n".join(out), removed


def edit_comments(text):
    lines = text.split("\n")
    out, i, removed = [], 0, 0
    while i < len(lines):
        if lines[i].lstrip().startswith("#"):
            j = i
            while j < len(lines) and lines[j].lstrip().startswith("#"):
                j += 1
            block = lines[i:j]
            if any(CITES.search(b) for b in block):
                keep = [b for b in block if re.search(r"Copyright|SPDX-License-Identifier", b)]
                out.extend(keep)
                removed += 1
            else:
                out.extend(block)
            i = j
            continue
        out.append(lines[i])
        i += 1
    return "\n".join(out), removed


def main():
    args = sys.argv[1:]
    global CHECK
    if "--check" in args:
        CHECK = True
        args.remove("--check")
    root = args[0]
    manual, total_desc, total_cites = [], 0, 0

    docs = os.path.join(root, "hack/gen/terraform-docs.json")
    found = 0
    if os.path.exists(docs):
        found += 1
        if CHECK:
            print("FACTS hack/gen/terraform-docs.json holds the Terraform provider's prose (MPL-2.0): delete it")
        else:
            os.remove(docs)
            print("purge: deleted hack/gen/terraform-docs.json")
    schemas = ["hack/gen/terraform-schema.json"]
    anthropic = os.path.join(root, "hack/gen/anthropic")
    if os.path.isdir(anthropic):
        schemas += sorted(f"hack/gen/anthropic/{f}" for f in os.listdir(anthropic) if f.endswith(".json"))
    for rel in schemas:
        if not os.path.exists(os.path.join(root, rel)):
            continue
        n = strip_schema(os.path.join(root, rel))
        found += n
        if n:
            print(f"FACTS {rel}: {n} descriptions" if CHECK else f"purge: {rel}: {n} descriptions removed")

    paths = [p for p in INPUT_FILES if os.path.exists(os.path.join(root, p))]
    for d in INPUT_DIRS:
        for r, _, files in os.walk(os.path.join(root, d)):
            paths += [os.path.relpath(os.path.join(r, f), root) for f in files]
    for rel in sorted(paths):
        p = os.path.join(root, rel)
        try:
            with open(p) as fh:
                text = fh.read()
        except UnicodeDecodeError:
            continue
        if "DO NOT EDIT" in "\n".join(text.split("\n")[:3]) or rel in REVIEWED:
            continue  # generated by a reviewed script, or read by hand
        if rel.endswith((".yaml", ".yml")):
            before = yaml.safe_load(text)
            gone = removable(before)
            new, nd = edit_yaml(text, lambda v: v not in gone)
            new, nc = edit_comments(new)
            try:
                ok = norm(yaml.safe_load(new)) == norm(drop_desc(before))
            except yaml.YAMLError:
                ok = False
            if not ok:
                # Fall back to writing the data back out: the license header
                # stays, other comments go.
                head = []
                for ln in text.split("\n"):
                    if not ln.startswith("#"):
                        break
                    if not CITES.search(ln):
                        head.append(ln)
                data = drop_desc(before)
                new = "\n".join(head + [""]) if head else ""
                new += yaml.safe_dump(data, sort_keys=False, allow_unicode=True, width=1 << 16)
                nd = count_desc(before) - count_desc(data)
                nc = 1
                if norm(yaml.safe_load(new)) != norm(data):
                    manual.append(f"{rel}: could not rewrite; edit by hand")
                    continue
                print(f"purge: {rel}: rewritten from its data (comments other than the header dropped)")
            if (nd or nc) and CHECK:
                found += nd + nc
                print(f"FACTS {rel}: {nd} descriptions or summaries, {nc} comments citing Terraform provider source")
                continue
            if nd or nc:
                with open(p, "w") as fh:
                    fh.write(new)
                total_desc += nd
                total_cites += nc
                print(f"purge: {rel}: {nd} descriptions, {nc} citation comments removed")
        else:
            if re.search(r"description", text) or CITES.search(text):
                manual.append(f"{rel}: not YAML; check its descriptions and citations by hand")
    print(f"purge: {total_desc} descriptions and {total_cites} citation comments removed")
    for m in manual:
        print(f"MANUAL {m}")
    if CHECK:
        if found or manual:
            print("Generator inputs must be facts only: no description or summary text from the vendor's "
                  "specification or the Terraform provider's docs or source (HFL-1167).")
        sys.exit(1 if found or manual else 0)
    sys.exit(1 if manual else 0)


if __name__ == "__main__":
    main()
