#!/usr/bin/env python3
"""Generate the schema_version=2 direct-install registry from plugins.json.

plugins.json is this repository's source manifest. The generated registry is the
only one published: it pins each plugin to its own versioned release assets so
every plugin keeps an independent version line in a shared store repository.
"""

from __future__ import annotations

import argparse
import json
import os
import re
import subprocess
import sys
import urllib.error
import urllib.parse
import urllib.request
from collections.abc import Mapping
from pathlib import Path
from typing import Any

SCOPED_TAG_RE = re.compile(r"^(.+)-v([0-9]+\.[0-9]+\.[0-9]+(?:\+[0-9A-Za-z.-]+)?)$")


class ReleaseNotReadyError(ValueError):
    """Raised when a plugin's target release or required platform artifacts are not yet published."""

DEFAULT_PLATFORMS: tuple[tuple[str, str], ...] = (
    ("linux", "amd64"),
    ("linux", "arm64"),
    ("darwin", "amd64"),
    ("darwin", "arm64"),
    ("windows", "amd64"),
    ("windows", "arm64"),
)

COPY_PLUGIN_FIELDS = (
    "id",
    "name",
    "description",
    "author",
    "version",
    "repository",
    "logo",
    "homepage",
    "license",
    "tags",
    "auth_required",
)


def github_token() -> str:
    token = os.environ.get("GITHUB_TOKEN") or os.environ.get("GH_TOKEN")
    if token:
        return token.strip()
    try:
        result = subprocess.run(
            ["gh", "auth", "token"],
            check=False,
            stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL,
            text=True,
            timeout=10,
        )
    except (OSError, subprocess.SubprocessError):
        return ""
    if result.returncode != 0:
        return ""
    return result.stdout.strip()


def github_headers(accept: str = "application/vnd.github+json") -> dict[str, str]:
    headers = {
        "Accept": accept,
        "User-Agent": "CLIProxyAPI-Plugins-Store-registry-v2-generator",
    }
    token = github_token()
    if token:
        headers["Authorization"] = f"Bearer {token}"
    return headers


def fetch_bytes(url: str, accept: str = "application/octet-stream") -> bytes:
    req = urllib.request.Request(url, headers=github_headers(accept))
    try:
        with urllib.request.urlopen(req, timeout=60) as response:
            return response.read()
    except urllib.error.HTTPError as exc:
        body = exc.read().decode("utf-8", "replace")[:500]
        raise RuntimeError(f"GET {url} failed: HTTP {exc.code}: {body}") from exc
    except urllib.error.URLError as exc:
        raise RuntimeError(f"GET {url} failed: {exc}") from exc


def fetch_json(url: str) -> dict[str, Any]:
    return json.loads(fetch_bytes(url, "application/vnd.github+json").decode("utf-8"))


def github_repo_parts(repository: str) -> tuple[str, str]:
    parsed = urllib.parse.urlparse(repository.strip())
    parts = [part for part in parsed.path.split("/") if part]
    if (
        parsed.scheme != "https"
        or parsed.netloc != "github.com"
        or parsed.query
        or parsed.fragment
    ):
        raise ValueError(
            f"repository must be https://github.com/{{owner}}/{{repo}}[/tree/{{ref}}[/{{path}}]]: {repository!r}"
        )
    if len(parts) == 2:
        pass
    elif len(parts) >= 4 and parts[2] == "tree":
        pass
    else:
        raise ValueError(
            f"repository must be https://github.com/{{owner}}/{{repo}}[/tree/{{ref}}[/{{path}}]]: {repository!r}"
        )
    owner, repo = parts[0], parts[1]
    if repo.endswith(".git"):
        raise ValueError(
            f"repository must not end with .git: {repository!r}"
        )
    return owner, repo


def normalize_version(version: str) -> str:
    version = version.strip()
    if len(version) > 1 and version[0] in "vV":
        return version[1:]
    return version


def release_tag_candidates(plugin_id: str, version: str) -> list[str]:
    """Release tags that may carry this plugin version, most specific first.

    New releases always use a plugin-scoped tag. The plain v<version> fallback
    exists only to resolve releases published before the shared release train was
    retired on 2026-09-18 (for example cpa-manager-plus 0.5.28 under v0.5.28);
    without it the generated registry could not pin those versions.
    """
    version = normalize_version(version)
    tags = []
    if plugin_id:
        tags.append(f"{plugin_id}-v{version}")
    tags.append(f"v{version}")
    return tags


def fetch_json_optional(url: str) -> dict[str, Any] | None:
    try:
        return fetch_json(url)
    except RuntimeError as exc:
        if "HTTP 404" in str(exc):
            return None
        raise


def release_for(repository: str, plugin_id: str, version: str) -> tuple[dict[str, Any], str]:
    """Resolve the release carrying a plugin version, and the tag it lives under."""
    owner, repo = github_repo_parts(repository)
    candidates = release_tag_candidates(plugin_id, version)
    for tag in candidates:
        url = f"https://api.github.com/repos/{urllib.parse.quote(owner)}/{urllib.parse.quote(repo)}/releases/tags/{urllib.parse.quote(tag)}"
        release = fetch_json_optional(url)
        if release is not None:
            return release, tag
    raise ReleaseNotReadyError(
        f"{plugin_id}: no GitHub release found for version {version} "
        f"(tried tags: {', '.join(candidates)})"
    )


def parse_checksums(data: bytes) -> dict[str, str]:
    out: dict[str, str] = {}
    for raw_line in data.decode("utf-8", "replace").splitlines():
        line = raw_line.strip()
        if not line or line.startswith("#"):
            continue
        fields = line.split()
        if len(fields) < 2:
            continue
        name = fields[1].lstrip("*")
        out[name] = fields[0].lower()
    return out


def checksum_map_from_release(release: dict[str, Any]) -> dict[str, str]:
    for asset in release.get("assets", []):
        if asset.get("name") == "checksums.txt" and asset.get("browser_download_url"):
            return parse_checksums(fetch_bytes(asset["browser_download_url"], "text/plain"))
    return {}


def artifact_sha256(asset: dict[str, Any], checksums: dict[str, str]) -> str:
    digest = str(asset.get("digest") or "").strip().lower()
    if digest.startswith("sha256:"):
        return digest.removeprefix("sha256:")
    name = str(asset.get("name") or "")
    if name in checksums:
        return checksums[name]
    raise ValueError(f"missing sha256 for asset {name}")


def format_artifact_url(
    template: str,
    *,
    asset_name: str,
    release_tag: str,
    plugin_id: str,
    version: str,
    goos: str,
    goarch: str,
    repository: str,
) -> str:
    if not template:
        return ""
    return template.format(
        asset_name=asset_name,
        tag=release_tag,
        release_tag=release_tag,
        plugin_id=plugin_id,
        version=version,
        goos=goos,
        goarch=goarch,
        repository=repository,
    )


def direct_artifacts(
    plugin: dict[str, Any],
    required_platforms: set[tuple[str, str]],
    artifact_url_template: str = "",
) -> list[dict[str, Any]]:
    plugin_id = plugin["id"].strip()
    version = normalize_version(plugin["version"])
    repository = plugin.get("repository", "").strip()
    if not repository:
        raise ValueError(f"{plugin_id}: repository is required to discover release assets")

    owner, repo = github_repo_parts(repository)
    repo_root = f"https://github.com/{owner}/{repo}"
    release, resolved_tag = release_for(repository, plugin_id, version)
    checksums = checksum_map_from_release(release)
    pattern = re.compile(
        r"^" + re.escape(plugin_id) + r"_" + re.escape(version) + r"_([^_]+)_([^_]+)\.zip$"
    )

    artifacts: list[dict[str, Any]] = []
    for asset in release.get("assets", []):
        name = str(asset.get("name") or "")
        match = pattern.match(name)
        if not match:
            continue
        goos, goarch = match.groups()
        url = format_artifact_url(
            artifact_url_template,
            asset_name=name,
            release_tag=str(release.get("tag_name") or resolved_tag),
            plugin_id=plugin_id,
            version=version,
            goos=goos,
            goarch=goarch,
            repository=repo_root,
        ) or str(asset.get("browser_download_url") or asset.get("url") or "").strip()
        if not url:
            raise ValueError(f"{plugin_id}: asset {name} missing download URL")
        artifacts.append(
            {
                "goos": goos,
                "goarch": goarch,
                "url": url,
                "sha256": artifact_sha256(asset, checksums),
                "size": int(asset.get("size") or 0),
            }
        )

    if not artifacts:
        raise ReleaseNotReadyError(f"{plugin_id}: no release assets found for version {version}")

    found = {(item["goos"], item["goarch"]) for item in artifacts}
    missing = sorted(required_platforms - found)
    if missing:
        formatted = ", ".join(f"{goos}/{goarch}" for goos, goarch in missing)
        raise ReleaseNotReadyError(f"{plugin_id}: missing required artifacts for {formatted}")

    order = {platform: index for index, platform in enumerate(DEFAULT_PLATFORMS)}
    artifacts.sort(key=lambda item: (order.get((item["goos"], item["goarch"]), 999), item["goos"], item["goarch"]))
    return artifacts


def convert_plugin(
    plugin: dict[str, Any],
    required_platforms: set[tuple[str, str]],
    artifact_url_template: str = "",
) -> dict[str, Any]:
    converted = {key: plugin[key] for key in COPY_PLUGIN_FIELDS if key in plugin}
    converted["version"] = normalize_version(str(plugin.get("version") or ""))
    if not converted["version"]:
        raise ValueError(f"{plugin.get('id', '<unknown>')}: version is required for schema v2 direct install")
    converted["install"] = {
        "type": "direct",
        "artifacts": direct_artifacts(plugin, required_platforms, artifact_url_template),
    }
    return converted


def plugin_id_from_tag(tag: str) -> str:
    match = SCOPED_TAG_RE.match(tag.strip())
    return match.group(1) if match else ""


def split_plugin_ids(values: list[str] | None) -> set[str]:
    out: set[str] = set()
    for raw in values or []:
        for token in re.split(r"[\s,]+", raw.strip()):
            if token:
                out.add(token)
    return out


def resolve_required_plugins(
    cli_values: list[str] | None = None,
    env: Mapping[str, str] | None = None,
) -> set[str]:
    env_map = os.environ if env is None else env
    required = split_plugin_ids(cli_values)
    if required:
        return required
    env_required = env_map.get("REQUIRE_PLUGINS", "").strip()
    if env_required:
        return split_plugin_ids([env_required])
    if env_map.get("GITHUB_ACTIONS", "").strip().lower() == "true":
        for key in ("TAG", "GITHUB_REF_NAME"):
            pid = plugin_id_from_tag(env_map.get(key, ""))
            if pid:
                return {pid}
    return set()


def load_fallback_plugins(fallback_registry: Path | None) -> dict[str, dict[str, Any]]:
    if fallback_registry is None or not fallback_registry.exists():
        return {}
    data = json.loads(fallback_registry.read_text(encoding="utf-8"))
    out: dict[str, dict[str, Any]] = {}
    for item in data.get("plugins", []):
        if not isinstance(item, dict):
            continue
        plugin_id = str(item.get("id") or "").strip()
        if plugin_id:
            out[plugin_id] = item
    return out


def generate(
    source: Path,
    required_platforms: set[tuple[str, str]],
    artifact_url_template: str = "",
    *,
    fallback_registry: Path | None = None,
    required_plugins: set[str] | None = None,
) -> dict[str, Any]:
    registry = json.loads(source.read_text(encoding="utf-8"))
    required = set(required_plugins or ())
    fallback_enabled = fallback_registry is not None
    fallback_by_id = load_fallback_plugins(fallback_registry) if fallback_enabled else {}

    plugins_out: list[dict[str, Any]] = []
    for plugin in registry.get("plugins", []):
        plugin_id = str(plugin.get("id") or "").strip()
        target_version = normalize_version(str(plugin.get("version") or ""))
        try:
            plugins_out.append(convert_plugin(plugin, required_platforms, artifact_url_template))
        except ReleaseNotReadyError as exc:
            if not fallback_enabled or plugin_id in required:
                raise
            fallback = fallback_by_id.get(plugin_id)
            fallback_version = (
                normalize_version(str(fallback.get("version") or "")) if fallback else ""
            )
            if fallback and fallback_version and fallback_version != target_version:
                print(
                    f"WARNING: {plugin_id} v{target_version} release not ready ({exc}); "
                    f"keeping published v{fallback_version} from {fallback_registry}",
                    file=sys.stderr,
                )
                plugins_out.append(convert_plugin(fallback, required_platforms, artifact_url_template))
                continue
            if required:
                print(
                    f"WARNING: {plugin_id} v{target_version} release not ready ({exc}) "
                    f"and no prior fallback entry in {fallback_registry}; omitting unreleased plugin",
                    file=sys.stderr,
                )
                continue
            raise

    return {
        "schema_version": 2,
        "plugins": plugins_out,
    }


def resolve_fallback_registry(
    args: argparse.Namespace,
    env: Mapping[str, str] | None = None,
) -> Path | None:
    if args.strict:
        return None
    if args.fallback_registry is not None:
        raw = args.fallback_registry.strip()
        return Path(raw) if raw else None
    env_map = os.environ if env is None else env
    if not args.check and env_map.get("GITHUB_ACTIONS", "").strip().lower() == "true":
        return Path("registry-v2.json")
    return None


def main() -> int:
    parser = argparse.ArgumentParser(description="Generate schema_version=2 direct-install registry.")
    parser.add_argument("--source", default="plugins.json", help="source plugin manifest path")
    parser.add_argument("--output", default="registry-v2.json", help="output v2 registry path")
    parser.add_argument(
        "--artifact-url-template",
        default="",
        help=(
            "optional artifact URL template; supports {asset_name}, {tag}, {release_tag}, "
            "{plugin_id}, {version}, {goos}, {goarch}, {repository}. If omitted, uses GitHub release URLs."
        ),
    )
    parser.add_argument(
        "--allow-missing-platforms",
        action="store_true",
        help="do not require the standard six GOOS/GOARCH artifacts",
    )
    parser.add_argument(
        "--fallback-registry",
        default=None,
        help=(
            "optional existing schema v2 registry used to preserve unrelated plugins whose "
            "target release is not published yet (pass '' to disable; defaults to "
            "registry-v2.json inside GitHub Actions unless --strict or --check is set)"
        ),
    )
    parser.add_argument(
        "--require-plugin",
        action="append",
        default=[],
        help=(
            "plugin ID that must resolve to its declared plugins.json version and cannot fall "
            "back (repeatable; auto-detected from TAG/GITHUB_REF_NAME in GitHub Actions)"
        ),
    )
    parser.add_argument(
        "--strict",
        action="store_true",
        help="fail if any plugin in plugins.json lacks a complete release for its declared version",
    )
    parser.add_argument("--check", action="store_true", help="fail if output is not already up to date")
    args = parser.parse_args()

    required_platforms = set() if args.allow_missing_platforms else set(DEFAULT_PLATFORMS)
    source = Path(args.source)
    output = Path(args.output)
    fallback_registry = resolve_fallback_registry(args)
    required_plugins = resolve_required_plugins(args.require_plugin)
    generated = generate(
        source,
        required_platforms,
        args.artifact_url_template,
        fallback_registry=fallback_registry,
        required_plugins=required_plugins,
    )
    content = json.dumps(generated, ensure_ascii=False, indent=2) + "\n"

    if args.check:
        existing = output.read_text(encoding="utf-8") if output.exists() else ""
        if existing != content:
            print(f"{output} is not up to date; run scripts/generate-registry-v2.py", file=sys.stderr)
            return 1
        print(f"{output} is up to date")
        return 0

    output.write_text(content, encoding="utf-8")
    print(f"wrote {output} with {len(generated['plugins'])} plugin(s)")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
