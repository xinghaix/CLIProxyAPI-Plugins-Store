#!/usr/bin/env python3
"""Prune stale release directories from the jsDelivr cdn branch worktree.

Only top-level directories actively referenced by registry-v2.json (plus explicit
--keep-dir entries such as the current TAG and 'latest') are kept. Fails closed
if registry-v2.json references no CDN tag directories so a malformed manifest
cannot wipe the cdn branch.
"""

from __future__ import annotations

import argparse
import json
import re
import shutil
import sys
from pathlib import Path
from typing import Iterable

CDN_URL_TAG_RE = re.compile(r"@cdn/([^/]+)/[^/]+$")
ALWAYS_KEEP_DIRS = {".git"}


def referenced_tag_dirs(registry_path: Path) -> set[str]:
    data = json.loads(registry_path.read_text(encoding="utf-8"))
    plugins = data.get("plugins")
    if not isinstance(plugins, list) or not plugins:
        raise ValueError(f"{registry_path}: expected non-empty 'plugins' array")

    tag_dirs: set[str] = set()
    for plugin in plugins:
        if not isinstance(plugin, dict):
            continue
        install = plugin.get("install") or {}
        artifacts = install.get("artifacts") or []
        for art in artifacts:
            if not isinstance(art, dict):
                continue
            url = str(art.get("url") or "").strip()
            match = CDN_URL_TAG_RE.search(url)
            if match:
                tag_dir = match.group(1).strip()
                if tag_dir and tag_dir not in (".", ".."):
                    tag_dirs.add(tag_dir)

    if not tag_dirs:
        raise ValueError(f"{registry_path}: no @cdn/<tag>/<asset> artifact URLs found; refusing to prune")
    return tag_dirs


def prune_cdn_dir(
    cdn_dir: Path,
    registry_path: Path,
    extra_keep_dirs: Iterable[str] = (),
    *,
    dry_run: bool = False,
) -> tuple[list[str], list[str]]:
    keep = set(ALWAYS_KEEP_DIRS) | referenced_tag_dirs(registry_path)
    for name in extra_keep_dirs:
        cleaned = name.strip().strip("/")
        if cleaned and "/" not in cleaned and cleaned not in (".", ".."):
            keep.add(cleaned)

    kept: list[str] = []
    removed: list[str] = []
    for entry in sorted(cdn_dir.iterdir(), key=lambda p: p.name):
        if not entry.is_dir() or entry.is_symlink():
            continue
        if entry.name in keep:
            kept.append(entry.name)
            continue
        removed.append(entry.name)
        if not dry_run:
            shutil.rmtree(entry)

    return kept, removed


def main() -> int:
    parser = argparse.ArgumentParser(description="Prune stale release directories from the cdn branch.")
    parser.add_argument("--cdn-dir", default=".", help="path to checked-out cdn branch worktree")
    parser.add_argument("--registry", default="registry-v2.json", help="path to cdn registry-v2.json")
    parser.add_argument(
        "--keep-dir",
        action="append",
        default=[],
        help="additional top-level directory name to preserve (repeatable, e.g. latest)",
    )
    parser.add_argument("--dry-run", action="store_true", help="print directories to remove without deleting")
    args = parser.parse_args()

    cdn_dir = Path(args.cdn_dir)
    registry_path = Path(args.registry)
    if not registry_path.is_absolute():
        candidate = cdn_dir / registry_path
        if candidate.exists():
            registry_path = candidate

    kept, removed = prune_cdn_dir(cdn_dir, registry_path, args.keep_dir, dry_run=args.dry_run)
    action = "would remove" if args.dry_run else "removed"
    print(f"cdn prune: kept {len(kept)} dir(s) {kept}; {action} {len(removed)} stale dir(s) {removed}")
    return 0


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except ValueError as exc:
        print(f"ERROR: {exc}", file=sys.stderr)
        raise SystemExit(1)
