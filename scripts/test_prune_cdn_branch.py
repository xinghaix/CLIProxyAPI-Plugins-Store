#!/usr/bin/env python3
"""Unit tests for scripts/prune-cdn-branch.py."""

from __future__ import annotations

import importlib.util
import json
import tempfile
import unittest
from pathlib import Path


SCRIPT_PATH = Path(__file__).with_name("prune-cdn-branch.py")
SPEC = importlib.util.spec_from_file_location("prune_cdn_branch", SCRIPT_PATH)
assert SPEC is not None and SPEC.loader is not None
MOD = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(MOD)


class PruneCdnBranchTest(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.cdn = Path(self.tmp.name)
        self.registry = self.cdn / "registry-v2.json"

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def _write_registry(self, tags: list[str]) -> None:
        plugins = []
        for idx, tag in enumerate(tags):
            plugins.append(
                {
                    "id": f"plugin-{idx}",
                    "version": "1.0.0",
                    "install": {
                        "type": "direct",
                        "artifacts": [
                            {
                                "goos": "linux",
                                "goarch": "amd64",
                                "url": f"https://cdn.jsdelivr.net/gh/owner/repo@cdn/{tag}/plugin-{idx}_1.0.0_linux_amd64.zip",
                                "sha256": "a" * 64,
                                "size": 100,
                            }
                        ],
                    },
                }
            )
        self.registry.write_text(json.dumps({"schema_version": 2, "plugins": plugins}), encoding="utf-8")

    def test_prunes_stale_dirs_and_preserves_active_and_metadata(self) -> None:
        self._write_registry(["relay-signature-compat-v0.3.14", "cursor-oauth-v0.6.4"])
        for d in [
            ".git",
            "latest",
            "relay-signature-compat-v0.3.14",
            "relay-signature-compat-v0.3.12",
            "cursor-oauth-v0.6.4",
            "cursor-oauth-v0.6.3",
            "v0.5.28",
        ]:
            (self.cdn / d).mkdir()
            (self.cdn / d / "dummy").write_text("x", encoding="utf-8")
        (self.cdn / "README.md").write_text("readme", encoding="utf-8")

        kept, removed = MOD.prune_cdn_dir(self.cdn, self.registry, extra_keep_dirs=["latest"])
        self.assertEqual(kept, [".git", "cursor-oauth-v0.6.4", "latest", "relay-signature-compat-v0.3.14"])
        self.assertEqual(removed, ["cursor-oauth-v0.6.3", "relay-signature-compat-v0.3.12", "v0.5.28"])
        self.assertTrue((self.cdn / "README.md").is_file())
        self.assertTrue((self.cdn / "registry-v2.json").is_file())
        self.assertTrue((self.cdn / ".git").is_dir())
        self.assertTrue((self.cdn / "latest").is_dir())
        self.assertFalse((self.cdn / "v0.5.28").exists())
        self.assertFalse((self.cdn / "cursor-oauth-v0.6.3").exists())

    def test_fails_closed_when_no_cdn_urls_in_registry(self) -> None:
        self.registry.write_text(
            json.dumps(
                {
                    "schema_version": 2,
                    "plugins": [
                        {
                            "id": "p",
                            "version": "1.0.0",
                            "install": {
                                "type": "direct",
                                "artifacts": [
                                    {"url": "https://github.com/owner/repo/releases/download/p-v1.0.0/a.zip"}
                                ],
                            },
                        }
                    ],
                }
            ),
            encoding="utf-8",
        )
        (self.cdn / "p-v1.0.0").mkdir()
        with self.assertRaises(ValueError):
            MOD.prune_cdn_dir(self.cdn, self.registry)
        self.assertTrue((self.cdn / "p-v1.0.0").is_dir())


if __name__ == "__main__":
    unittest.main()
