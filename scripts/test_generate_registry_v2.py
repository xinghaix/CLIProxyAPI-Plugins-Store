#!/usr/bin/env python3
"""Unit tests for scripts/generate-registry-v2.py release decoupling."""

from __future__ import annotations

import argparse
import importlib.util
import json
import tempfile
import unittest
from pathlib import Path
from unittest import mock


SCRIPT_PATH = Path(__file__).with_name("generate-registry-v2.py")
SPEC = importlib.util.spec_from_file_location("generate_registry_v2", SCRIPT_PATH)
assert SPEC is not None and SPEC.loader is not None
MOD = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(MOD)


def make_release(plugin_id: str, version: str, platforms=None) -> dict:
    tag = f"{plugin_id}-v{version}"
    platforms = MOD.DEFAULT_PLATFORMS if platforms is None else platforms
    assets = []
    for goos, goarch in platforms:
        name = f"{plugin_id}_{version}_{goos}_{goarch}.zip"
        assets.append(
            {
                "name": name,
                "browser_download_url": f"https://github.com/owner/repo/releases/download/{tag}/{name}",
                "digest": f"sha256:{'a' * 64}",
                "size": 1234,
            }
        )
    return {"tag_name": tag, "assets": assets}


class GenerateRegistryV2Test(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        self.source = self.root / "plugins.json"
        self.fallback = self.root / "registry-v2.json"

        self.source.write_text(
            json.dumps(
                {
                    "plugins": [
                        {
                            "id": "relay-signature-compat",
                            "name": "Relay Signature Compat",
                            "description": "Relay v0.3.14",
                            "author": "xinghaix",
                            "version": "0.3.14",
                            "repository": "https://github.com/owner/repo/tree/main/plugins/relay-signature-compat",
                            "logo": "",
                            "homepage": "https://github.com/owner/repo/tree/main/plugins/relay-signature-compat",
                            "license": "MIT",
                            "tags": ["relay"],
                        },
                        {
                            "id": "cursor-oauth",
                            "name": "Cursor OAuth",
                            "description": "Cursor v0.6.4",
                            "author": "kilolonion",
                            "version": "0.6.4",
                            "repository": "https://github.com/owner/repo/tree/main/plugins/cursor-oauth",
                            "logo": "",
                            "homepage": "https://github.com/owner/repo/tree/main/plugins/cursor-oauth",
                            "license": "MIT",
                            "tags": ["cursor"],
                        },
                    ]
                }
            ),
            encoding="utf-8",
        )
        self.fallback.write_text(
            json.dumps(
                {
                    "schema_version": 2,
                    "plugins": [
                        {
                            "id": "relay-signature-compat",
                            "name": "Relay Signature Compat",
                            "description": "Relay v0.3.12",
                            "author": "xinghaix",
                            "version": "0.3.12",
                            "repository": "https://github.com/owner/repo",
                            "logo": "",
                            "homepage": "https://github.com/owner/repo/tree/main/plugins/relay-signature-compat",
                            "license": "MIT",
                            "tags": ["relay"],
                            "install": {"type": "direct", "artifacts": []},
                        },
                        {
                            "id": "cursor-oauth",
                            "name": "Cursor OAuth",
                            "description": "Cursor v0.6.3",
                            "author": "kilolonion",
                            "version": "0.6.3",
                            "repository": "https://github.com/owner/repo",
                            "logo": "",
                            "homepage": "https://github.com/owner/repo/tree/main/plugins/cursor-oauth",
                            "license": "MIT",
                            "tags": ["cursor"],
                            "install": {"type": "direct", "artifacts": []},
                        },
                    ],
                }
            ),
            encoding="utf-8",
        )

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def _mock_fetch(self, releases: dict[str, dict | Exception]):
        def fake_fetch_json_optional(url: str):
            tag = url.rsplit("/", 1)[-1]
            entry = releases.get(tag)
            if isinstance(entry, Exception):
                raise entry
            return entry

        return mock.patch.object(MOD, "fetch_json_optional", side_effect=fake_fetch_json_optional)

    def test_strict_mode_fails_when_unrelated_release_missing(self) -> None:
        releases = {
            "relay-signature-compat-v0.3.14": make_release("relay-signature-compat", "0.3.14"),
            "cursor-oauth-v0.6.3": make_release("cursor-oauth", "0.6.3"),
        }
        with self._mock_fetch(releases):
            with self.assertRaises(MOD.ReleaseNotReadyError):
                MOD.generate(self.source, set(MOD.DEFAULT_PLATFORMS))

    def test_fallback_preserves_unrelated_plugin_and_applies_cdn_template(self) -> None:
        releases = {
            "relay-signature-compat-v0.3.14": make_release("relay-signature-compat", "0.3.14"),
            "cursor-oauth-v0.6.3": make_release("cursor-oauth", "0.6.3"),
        }
        tpl = "https://cdn.jsdelivr.net/gh/owner/repo@cdn/{tag}/{asset_name}"
        with self._mock_fetch(releases):
            result = MOD.generate(
                self.source,
                set(MOD.DEFAULT_PLATFORMS),
                tpl,
                fallback_registry=self.fallback,
                required_plugins={"relay-signature-compat"},
            )
        by_id = {p["id"]: p for p in result["plugins"]}
        self.assertEqual(by_id["relay-signature-compat"]["version"], "0.3.14")
        self.assertEqual(by_id["cursor-oauth"]["version"], "0.6.3")
        self.assertEqual(by_id["cursor-oauth"]["description"], "Cursor v0.6.3")
        self.assertEqual(
            by_id["cursor-oauth"]["install"]["artifacts"][0]["url"],
            "https://cdn.jsdelivr.net/gh/owner/repo@cdn/cursor-oauth-v0.6.3/cursor-oauth_0.6.3_linux_amd64.zip",
        )
        self.assertEqual(
            by_id["relay-signature-compat"]["install"]["artifacts"][0]["url"],
            "https://cdn.jsdelivr.net/gh/owner/repo@cdn/relay-signature-compat-v0.3.14/relay-signature-compat_0.3.14_linux_amd64.zip",
        )

    def test_required_plugin_never_falls_back(self) -> None:
        releases = {
            "relay-signature-compat-v0.3.12": make_release("relay-signature-compat", "0.3.12"),
            "cursor-oauth-v0.6.4": make_release("cursor-oauth", "0.6.4"),
        }
        with self._mock_fetch(releases):
            with self.assertRaises(MOD.ReleaseNotReadyError):
                MOD.generate(
                    self.source,
                    set(MOD.DEFAULT_PLATFORMS),
                    fallback_registry=self.fallback,
                    required_plugins={"relay-signature-compat"},
                )

    def test_partial_platform_release_falls_back_for_unrelated_plugin(self) -> None:
        releases = {
            "relay-signature-compat-v0.3.14": make_release("relay-signature-compat", "0.3.14"),
            "cursor-oauth-v0.6.4": make_release("cursor-oauth", "0.6.4", platforms=[("linux", "amd64")]),
            "cursor-oauth-v0.6.3": make_release("cursor-oauth", "0.6.3"),
        }
        with self._mock_fetch(releases):
            result = MOD.generate(
                self.source,
                set(MOD.DEFAULT_PLATFORMS),
                fallback_registry=self.fallback,
                required_plugins={"relay-signature-compat"},
            )
        by_id = {p["id"]: p for p in result["plugins"]}
        self.assertEqual(by_id["cursor-oauth"]["version"], "0.6.3")

    def test_api_runtime_error_never_falls_back(self) -> None:
        releases = {
            "relay-signature-compat-v0.3.14": make_release("relay-signature-compat", "0.3.14"),
            "cursor-oauth-v0.6.4": RuntimeError("GET failed: HTTP 500: boom"),
            "cursor-oauth-v0.6.3": make_release("cursor-oauth", "0.6.3"),
        }
        with self._mock_fetch(releases):
            with self.assertRaises(RuntimeError):
                MOD.generate(
                    self.source,
                    set(MOD.DEFAULT_PLATFORMS),
                    fallback_registry=self.fallback,
                    required_plugins={"relay-signature-compat"},
                )

    def test_unreleased_brand_new_unrelated_plugin_omitted_when_required_set(self) -> None:
        data = json.loads(self.source.read_text(encoding="utf-8"))
        data["plugins"].append(
            {
                "id": "brand-new",
                "name": "Brand New",
                "description": "New plugin",
                "author": "xinghaix",
                "version": "0.1.0",
                "repository": "https://github.com/owner/repo/tree/main/plugins/brand-new",
                "logo": "",
                "homepage": "https://github.com/owner/repo/tree/main/plugins/brand-new",
                "license": "MIT",
                "tags": [],
            }
        )
        self.source.write_text(json.dumps(data), encoding="utf-8")
        releases = {
            "relay-signature-compat-v0.3.14": make_release("relay-signature-compat", "0.3.14"),
            "cursor-oauth-v0.6.3": make_release("cursor-oauth", "0.6.3"),
        }
        with self._mock_fetch(releases):
            result = MOD.generate(
                self.source,
                set(MOD.DEFAULT_PLATFORMS),
                fallback_registry=self.fallback,
                required_plugins={"relay-signature-compat"},
            )
        self.assertEqual([p["id"] for p in result["plugins"]], ["relay-signature-compat", "cursor-oauth"])

        # Without required_plugins, brand-new plugin with no fallback still fails.
        with self._mock_fetch(releases):
            with self.assertRaises(MOD.ReleaseNotReadyError):
                MOD.generate(
                    self.source,
                    set(MOD.DEFAULT_PLATFORMS),
                    fallback_registry=self.fallback,
                )

    def test_env_inference_for_existing_ci_runs(self) -> None:
        self.assertEqual(
            MOD.resolve_required_plugins([], {"GITHUB_ACTIONS": "true", "TAG": "relay-signature-compat-v0.3.14"}),
            {"relay-signature-compat"},
        )
        self.assertEqual(
            MOD.resolve_required_plugins(
                [],
                {"GITHUB_ACTIONS": "true", "GITHUB_REF_NAME": "relay-signature-compat-v0.3.14"},
            ),
            {"relay-signature-compat"},
        )
        self.assertEqual(
            MOD.resolve_required_plugins(["cursor-oauth"], {"GITHUB_ACTIONS": "true", "TAG": "relay-signature-compat-v0.3.14"}),
            {"cursor-oauth"},
        )
        self.assertEqual(
            MOD.resolve_required_plugins([], {"TAG": "relay-signature-compat-v0.3.14"}),
            set(),
        )

        ns = argparse.Namespace(strict=False, fallback_registry=None, check=False)
        self.assertEqual(MOD.resolve_fallback_registry(ns, {"GITHUB_ACTIONS": "true"}), Path("registry-v2.json"))
        self.assertIsNone(MOD.resolve_fallback_registry(ns, {}))
        ns_check = argparse.Namespace(strict=False, fallback_registry=None, check=True)
        self.assertIsNone(MOD.resolve_fallback_registry(ns_check, {"GITHUB_ACTIONS": "true"}))
        ns_strict = argparse.Namespace(strict=True, fallback_registry="registry-v2.json", check=False)
        self.assertIsNone(MOD.resolve_fallback_registry(ns_strict, {"GITHUB_ACTIONS": "true"}))


if __name__ == "__main__":
    unittest.main()
