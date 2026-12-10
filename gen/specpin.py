#!/usr/bin/env python3
# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
"""Pin the specs vendor.yaml names, and download the ones pinned by checksum.

  specpin.py <vendor.yaml>

A spec with a url is pinned either by a 40-character commit in that url or,
for one served from a vendor's own host, by `sha256`, the checksum of the file.
This downloads each `sha256` spec to its `file` (relative to vendor.yaml) unless
the file already has that checksum. Specs pinned by commit are the vendor
repository's own fetch-specs.sh's to download. A spec without a url is a file
kept in the repository.

krmgen.py calls check() on every run, so no kind is generated from a spec that
is not the pinned one.
"""
import hashlib, os, re, sys, urllib.request

import yaml

COMMIT = re.compile(r"/[0-9a-f]{40}(/|$)")
SHA256 = re.compile(r"[0-9a-f]{64}")


def digest(data):
    return hashlib.sha256(data).hexdigest()


def pin(spec):
    """"sha256", "commit", "file" (kept in the repository) or None (unpinned)."""
    if spec.get("sha256") is not None:
        return "sha256"
    url = spec.get("url")
    if not url:
        return "file"
    return "commit" if COMMIT.search(url) else None


def changed(spec, got):
    return (f"{spec['file']} is not the pinned spec: sha256 {got}, vendor.yaml pins {spec['sha256']}. "
            "If the vendor changed it, review the change, update sha256 and regenerate.")


def check(spec, base):
    """Exit unless the spec is pinned and, by checksum, its file is the pinned one."""
    how = pin(spec)
    if how is None:
        sys.exit(f"{spec['file']}: {spec['url']} is not pinned: put a commit in the url, "
                 "or set sha256 to the file's checksum")
    if how != "sha256":
        return
    if not SHA256.fullmatch(str(spec["sha256"])):
        sys.exit(f"{spec['file']}: sha256 must be 64 lowercase hex characters")
    with open(os.path.join(base, spec["file"]), "rb") as f:
        got = digest(f.read())
    if got != spec["sha256"]:
        sys.exit(changed(spec, got))


def download(url):
    # urllib's own User-Agent: Scaleway's site answers a name it does not
    # know with a browser challenge.
    with urllib.request.urlopen(url, timeout=120) as r:
        return r.read()


def fetch(spec, base):
    path = os.path.join(base, spec["file"])
    if os.path.isfile(path):
        with open(path, "rb") as f:
            if digest(f.read()) == spec["sha256"]:
                return
    if not str(spec.get("url", "")).startswith("https://"):
        sys.exit(f"{spec['file']}: a spec pinned by sha256 needs an https url to download")
    data = download(spec["url"])
    if digest(data) != spec["sha256"]:
        sys.exit(changed(spec, digest(data)))
    os.makedirs(os.path.dirname(path) or ".", exist_ok=True)
    with open(path + ".part", "wb") as f:
        f.write(data)
    os.replace(path + ".part", path)


def main():
    cfg_path = sys.argv[1]
    with open(cfg_path) as f:
        cfg = yaml.safe_load(f)
    base = os.path.dirname(os.path.abspath(cfg_path))
    for spec in cfg["specs"]:
        if pin(spec) == "sha256":
            fetch(spec, base)
            check(spec, base)


if __name__ == "__main__":
    main()
