"""End-to-end MCP tests for cross-repo knowledge federation, KB deltas, and publication."""

import asyncio
import json
import os
import shutil
import socket
import stat
import subprocess
from pathlib import Path
from typing import Any

# pytest registers the imported bridge_home fixture for this module.
from test_operator_socket import operate
from test_stdio_conversation import (
    assert_tool_error,
    bridge_home,  # noqa: F401
    call,
    connect,
)

GROUP_NAME = "platform-core"
API_README_HUMAN = (
    "# repo_api\n\n"
    "Human-authored architecture overview.\n"
    "Preserve exact punctuation, spacing, and trailing line breaks.\n"
)
API_AUTH_SOURCE = (
    "package auth\n\n"
    "// TokenTTLSeconds is the access token lifetime.\n"
    "const TokenTTLSeconds = 900\n\n"
    "// HeaderName carries the bearer credential across services.\n"
    'const HeaderName = "X-Service-Token"\n'
)
API_AUTH_UPDATED = (
    "package auth\n\n"
    "// TokenTTLSeconds is the access token lifetime.\n"
    "const TokenTTLSeconds = 1800 // doubled after security review\n\n"
    "// HeaderName carries the bearer credential across services.\n"
    'const HeaderName = "X-Service-Token"\n'
)


def _git_bin() -> str:
    """Resolve the absolute path to git for initializing test repositories."""
    executable = shutil.which("git")
    assert executable is not None, "git executable is required for e2e tests"
    return executable


def _run_git(repo: Path, *args: str) -> None:
    """Run git against repo with isolated configuration and no shell."""
    env = {
        "PATH": os.defpath,
        "GIT_CONFIG_GLOBAL": "/dev/null",
        "GIT_CONFIG_NOSYSTEM": "1",
        "GIT_AUTHOR_NAME": "Test Author",
        "GIT_AUTHOR_EMAIL": "test@example.com",
        "GIT_COMMITTER_NAME": "Test Author",
        "GIT_COMMITTER_EMAIL": "test@example.com",
    }
    # The test runs git with a resolved executable and explicit argument list (no shell).
    # nosemgrep: dangerous-subprocess-use-audit
    subprocess.run(  # noqa: S603
        [_git_bin(), "-C", str(repo), *args],
        env=env,
        check=True,
        capture_output=True,
        text=True,
    )


def _init_git_repo(root: Path, files: dict[str, str]) -> Path:
    """Create a real Git repository with committed files."""
    root.mkdir(parents=True, exist_ok=True)
    _run_git(root, "init", "-q")
    for rel_path, content in files.items():
        target = root / rel_path
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(content, encoding="utf-8")
    _run_git(root, "add", ".")
    _run_git(root, "commit", "-q", "-m", "initial fixture commit")
    return root


def _operate_raw(home: Path, payload: dict[str, Any]) -> dict[str, Any]:
    """Send a raw JSON line to the operator Unix socket and decode the reply."""
    with socket.socket(socket.AF_UNIX) as client:
        client.settimeout(10)
        client.connect(str(home / "core.sock"))
        client.sendall(json.dumps(payload).encode("utf-8") + b"\n")
        with client.makefile("rb") as reader:
            response = json.loads(reader.readline())
    assert isinstance(response, dict)
    return response


def _setup_federated_repos(home: Path) -> tuple[Path, Path, Path]:
    """Create two separate Git repos and an outside secret file for escape tests."""
    repo_api = _init_git_repo(
        home / "repo_api",
        {
            "README.md": API_README_HUMAN,
            "auth/token.go": API_AUTH_SOURCE,
            "docs/notes.md": "# API Notes\n\nExisting API documentation.\n",
        },
    )
    repo_web = _init_git_repo(
        home / "repo_web",
        {
            "README.md": "# repo_web\n\nWeb frontend checkout.\n",
            "src/client.ts": 'export const API_HEADER = "X-Service-Token";\n',
        },
    )
    outside = home / "outside-secret.txt"
    outside.write_text("TOP_SECRET_OUTSIDE_REPO\n", encoding="utf-8")
    (repo_api / "auth" / "escape_link.txt").symlink_to(outside)
    return repo_api, repo_web, outside


async def _verify_evidence_and_escapes(api_client: Any, repo_api: Path) -> tuple[str, str]:
    """Exercise verified Tier 1 & Tier 2 recording plus hallucination and path-escape rejections."""
    fact_res = await call(
        api_client,
        "record_finding",
        submission_id="api-fact-1",
        scope="auth/token",
        kind="fact",
        claim="Access tokens expire after 900 seconds in auth/token.go.",
        evidence=[
            {
                "path": "auth/token.go",
                "start_line": 4,
                "end_line": 4,
                "excerpt": "const TokenTTLSeconds = 900",
            }
        ],
    )
    assert fact_res["tier"] == "live_verified"
    assert fact_res["status"] == "active"
    assert fact_res["claim"]["evidence"][0]["commit"] != ""

    contract_res = await call(
        api_client,
        "record_finding",
        submission_id="api-contract-1",
        scope="auth/headers",
        kind="contract",
        claim="API services authenticate requests via the X-Service-Token header.",
        propose_markdown=True,
        evidence=[
            {
                "path": "auth/token.go",
                "start_line": 7,
                "end_line": 7,
                "excerpt": 'const HeaderName = "X-Service-Token"',
            }
        ],
    )
    assert contract_res["tier"] == "pending_publish"
    assert contract_res["status"] == "active"

    # Hallucinated excerpt must be rejected deterministically.
    await assert_tool_error(
        api_client,
        "record_finding",
        "Evidence mismatch",
        submission_id="api-hallucinated",
        scope="auth/token",
        claim="Access tokens never expire.",
        evidence=[
            {
                "path": "auth/token.go",
                "start_line": 4,
                "end_line": 4,
                "excerpt": "const TokenTTLSeconds = 999999",
            }
        ],
    )

    # Relative path traversal escaping repo_api must be rejected.
    await assert_tool_error(
        api_client,
        "record_finding",
        "outside repository root",
        submission_id="api-traversal",
        scope="security",
        claim="Attempting parent traversal.",
        evidence=[
            {
                "path": "../outside-secret.txt",
                "start_line": 1,
                "end_line": 1,
                "excerpt": "TOP_SECRET_OUTSIDE_REPO",
            }
        ],
    )

    # Symlink escaping repo_api must also be rejected.
    assert (repo_api / "auth" / "escape_link.txt").is_symlink()
    await assert_tool_error(
        api_client,
        "record_finding",
        "outside repository root",
        submission_id="api-symlink",
        scope="security",
        claim="Attempting symlink escape.",
        evidence=[
            {
                "path": "auth/escape_link.txt",
                "start_line": 1,
                "end_line": 1,
                "excerpt": "TOP_SECRET_OUTSIDE_REPO",
            }
        ],
    )
    return fact_res["id"], contract_res["id"]


async def _verify_cross_repo_search_and_staleness(
    web_client: Any, repo_api: Path, fact_id: str, contract_id: str
) -> None:
    """Confirm cross-repo discovery from repo_web and automatic staleness after disk edit."""
    found_fact = await call(web_client, "search_kb", query="tokens expire 900")
    fact_claims = {c["id"]: c for c in found_fact["claims"]}
    assert fact_id in fact_claims
    assert fact_claims[fact_id]["repo"] == "repo_api"
    assert fact_claims[fact_id]["status"] == "active"

    found_contract = await call(
        web_client, "search_kb", query="X-Service-Token header", kind="contract"
    )
    contract_claims = {c["id"]: c for c in found_contract["claims"]}
    assert contract_id in contract_claims
    assert contract_claims[contract_id]["kind"] == "contract"
    assert contract_claims[contract_id]["tier"] == "pending_publish"

    # Mutate cited file in repo_api and verify lazy staleness flips Tier 1 claim to stale.
    token_file = repo_api / "auth" / "token.go"
    token_file.write_text(API_AUTH_UPDATED, encoding="utf-8")
    stat_info = token_file.stat()
    os.utime(token_file, ns=(stat_info.st_atime_ns, stat_info.st_mtime_ns + 2_000_000_000))

    after_edit = await call(web_client, "search_kb", query="expire 900 seconds")
    refreshed = {c["id"]: c for c in after_edit["claims"]}
    assert refreshed[fact_id]["status"] == "stale"


async def _verify_gap_workflow(api_client: Any, web_client: Any) -> None:
    """Open a knowledge gap from repo_web targeting repo_api and resolve it from repo_api."""
    gap_res = await call(
        web_client,
        "request_kb",
        submission_id="web-gap-1",
        target_repo="repo_api",
        scope="auth/headers",
        question="Which exact header carries service credentials in repo_api?",
    )
    gap = gap_res["gap"]
    gap_id = gap["id"]
    assert gap_id.startswith("g_")
    assert gap["status"] == "open"
    assert gap["target_repo"] == "repo_api"

    # Retrying with the same submission_id is idempotent.
    gap_retry = await call(
        web_client,
        "request_kb",
        submission_id="web-gap-1",
        target_repo="repo_api",
        scope="auth/headers",
        question="Which exact header carries service credentials in repo_api?",
    )
    assert gap_retry["idempotent"] is True
    assert gap_retry["gap"]["id"] == gap_id

    # Agent in repo_api resolves the gap with a disk-verified finding.
    resolved = await call(
        api_client,
        "record_finding",
        submission_id="api-resolve-gap-1",
        scope="auth/headers",
        kind="contract",
        claim="HeaderName in auth/token.go is X-Service-Token.",
        resolves_gap=gap_id,
        evidence=[
            {
                "path": "auth/token.go",
                "start_line": 7,
                "end_line": 7,
                "excerpt": 'const HeaderName = "X-Service-Token"',
            }
        ],
    )
    assert resolved["tier"] == "live_verified"

    after = await call(web_client, "search_kb", query="X-Service-Token")
    open_gap_ids = [g["id"] for g in after["open_gaps"]]
    assert gap_id not in open_gap_ids


def _verify_operator_publication_and_security(
    home: Path, repo_api: Path, contract_id: str, fact_id: str
) -> None:
    """Verify operator auth rejection, atomic Markdown publication, and human-text preservation."""
    bad_key = _operate_raw(
        home,
        {
            "version": 1,
            "key": "wrong-operator-key-value",
            "action": "operator_kb_list",
            "directory": str(repo_api),
        },
    )
    assert bad_key["error"] == "Operator key rejected"

    listed = operate(home, "operator_kb_list", directory=str(repo_api), include_stale=True)
    assert listed["group"] == GROUP_NAME
    listed_ids = {c["id"]: c for c in listed["claims"]}
    assert contract_id in listed_ids
    assert listed_ids[fact_id]["status"] == "stale"

    approved = operate(
        home,
        "operator_kb_approve",
        directory=str(repo_api),
        claim_id=contract_id,
        target_path="README.md",
    )
    assert approved["published"] is True
    assert approved["tier"] == "published"
    assert approved["target_path"] == "README.md"

    readme_bytes = (repo_api / "README.md").read_bytes()
    human_bytes = API_README_HUMAN.encode("utf-8")
    assert readme_bytes.startswith(human_bytes), "Human prose was not preserved byte-for-byte"
    readme_text = readme_bytes.decode("utf-8")
    assert "## Verified claims" in readme_text
    assert f"<!-- agentcy-claim: {contract_id} -->" in readme_text
    assert "auth/token.go:7" in readme_text

    # Rejecting a claim leaves README.md untouched byte-for-byte.
    rejected = operate(home, "operator_kb_reject", directory=str(repo_api), claim_id=fact_id)
    assert rejected["rejected"] is True
    assert rejected["tier"] == "rejected"
    assert (repo_api / "README.md").read_bytes() == readme_bytes


def test_cross_repo_kb_federation_and_publication(bridge_home: Path) -> None:  # noqa: F811
    """Drive two shims on separate Git repos through grouping, verification, gaps, and publish."""
    repo_api, repo_web, _ = _setup_federated_repos(bridge_home)

    # Group both repositories into one federation group via the operator protocol.
    api_group = operate(
        bridge_home, "operator_repo_group", directory=str(repo_api), group=GROUP_NAME
    )
    web_group = operate(
        bridge_home, "operator_repo_group", directory=str(repo_web), group=GROUP_NAME
    )
    assert api_group["group"] == GROUP_NAME
    assert web_group["group"] == GROUP_NAME

    async def exercise_federation() -> tuple[str, str]:
        async with (
            connect(bridge_home, repo_api) as api_client,
            connect(bridge_home, repo_web) as web_client,
        ):
            fact_id, contract_id = await _verify_evidence_and_escapes(api_client, repo_api)
            await _verify_cross_repo_search_and_staleness(web_client, repo_api, fact_id, contract_id)
            await _verify_gap_workflow(api_client, web_client)
            return fact_id, contract_id

    fact_id, contract_id = asyncio.run(exercise_federation())
    _verify_operator_publication_and_security(bridge_home, repo_api, contract_id, fact_id)

    kb_db = bridge_home / "knowledge.sqlite3"
    assert kb_db.exists()
    assert stat.S_IMODE(kb_db.stat().st_mode) == 0o600


def test_isolated_conversation_kb_deltas(bridge_home: Path) -> None:  # noqa: F811
    """Verify isolated claim_task and read_messages deliver incremental kb_deltas."""
    repo_api, _, _ = _setup_federated_repos(bridge_home)

    async def exercise_kb_deltas() -> None:
        async with (
            connect(bridge_home, repo_api) as lead,
            connect(bridge_home, repo_api) as w1,
            connect(bridge_home, repo_api) as w2,
        ):
            seeded = await call(
                lead,
                "record_finding",
                submission_id="seed-kb-1",
                scope="auth/token",
                claim="TokenTTLSeconds is 900 in auth/token.go.",
                evidence=[
                    {
                        "path": "auth/token.go",
                        "start_line": 4,
                        "end_line": 4,
                        "excerpt": "const TokenTTLSeconds = 900",
                    }
                ],
            )
            created = await call(
                lead,
                "create_conversation",
                brief="Isolated parallel audit with KB deltas",
                your_name="Lead",
                invitees=["Worker1", "Worker2"],
                isolated=True,
            )
            lead_tok = created["token"]
            w1_joined = await call(w1, "join_conversation", code=created["invitations"]["Worker1"])
            await call(w2, "join_conversation", code=created["invitations"]["Worker2"])

            await call(
                lead,
                "post_message",
                token=lead_tok,
                submission_id="pool-task-kb",
                body="Audit token expiration behavior.",
                kind="task",
                due_minutes=20,
            )

            claimed = await call(w1, "claim_task", token=w1_joined["token"], submission_id="kb-claim")
            assert [c["id"] for c in claimed["kb_deltas"]["claims"]] == [seeded["id"]]
            assert claimed["kb_deltas"]["latest_seq"] > 0

            # Peer-chat rejection in isolated mode directs workers to the knowledge base.
            await assert_tool_error(
                w1,
                "post_message",
                "Isolated conversations share findings through the knowledge base",
                token=w1_joined["token"],
                submission_id="peer-spam",
                body="Hey Worker2 check this out",
                to="Worker2",
            )

            # A subsequent finding arrives on Worker1's next read_messages, then advances the cursor.
            second = await call(
                lead,
                "record_finding",
                submission_id="seed-kb-2",
                scope="auth/headers",
                kind="contract",
                claim="HeaderName in auth/token.go is X-Service-Token.",
                evidence=[
                    {
                        "path": "auth/token.go",
                        "start_line": 7,
                        "end_line": 7,
                        "excerpt": 'const HeaderName = "X-Service-Token"',
                    }
                ],
            )
            page = await call(w1, "read_messages", token=w1_joined["token"], after=claimed["task_id"])
            assert [c["id"] for c in page["kb_deltas"]["claims"]] == [second["id"]]

            caught_up = await call(
                w1, "read_messages", token=w1_joined["token"], after=claimed["task_id"]
            )
            assert "kb_deltas" not in caught_up

            # A waiting read delivers and acknowledges a status-only change.
            (repo_api / "auth" / "token.go").write_text(API_AUTH_UPDATED, encoding="utf-8")
            await call(lead, "search_kb", query="TokenTTLSeconds")
            stale_page = await call(
                w1, "read_messages", token=w1_joined["token"], after=claimed["task_id"], wait_seconds=1
            )
            assert [(c["id"], c["status"]) for c in stale_page["kb_deltas"]["claims"]] == [
                (seeded["id"], "stale")
            ]
            repeated = await call(
                w1, "read_messages", token=w1_joined["token"], after=claimed["task_id"]
            )
            assert "kb_deltas" not in repeated

            assert await call(lead, "close_conversation", token=lead_tok) == {"closed": True}

    asyncio.run(exercise_kb_deltas())
