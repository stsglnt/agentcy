"""Join a local conversation from a remote-style HTTP client through the installed bridge."""

import asyncio
import base64
import json
import os
import socket
import subprocess
import time
from collections.abc import AsyncIterator, Iterator
from contextlib import asynccontextmanager
from pathlib import Path

import httpx2
import pytest
from entry_points import shim_command
from mcp import ClientSession
from mcp.client.streamable_http import streamable_http_client
from mcp.shared.exceptions import MCPError
from mcp.types import ImageContent, TextContent

# pytest registers the imported bridge_home fixture for this module.
from test_stdio_conversation import (  # noqa: F401
    bridge_home,
    call,
    call_blocks,
    connect,
    make_png,
)

TIMEOUT = 10
ACCESS_TOKEN = "e2e-access-token-" + "0" * 32
PUBLIC_HOST = "bridge.example.com"
BRIEF = "Check the retry behavior"
INITIALIZE = {
    "jsonrpc": "2.0",
    "id": 1,
    "method": "initialize",
    "params": {
        "protocolVersion": "2025-03-26",
        "capabilities": {},
        "clientInfo": {"name": "test", "version": "0"},
    },
}
MCP_HEADERS = {
    "Accept": "application/json, text/event-stream",
    "Authorization": f"Bearer {ACCESS_TOKEN}",
}


def free_port() -> int:
    """Ask the system for a loopback port that is free now."""
    with socket.socket() as probe:
        probe.bind(("127.0.0.1", 0))
        return probe.getsockname()[1]


@pytest.fixture
def http_bridge(bridge_home: Path) -> Iterator[str]:  # noqa: F811 - pytest fixture argument
    """Run the installed CLI in HTTP mode for one workspace and yield its MCP URL."""
    workspace = bridge_home / "workspace"
    workspace.mkdir()
    port = free_port()
    log_path = bridge_home / "http.log"
    with log_path.open("w") as log:
        # The test starts the project's own CLI with a fixed argument list and no shell.
        # nosemgrep: dangerous-subprocess-use-audit
        bridge = subprocess.Popen(  # noqa: S603
            [
                shim_command(),
                "--http",
                str(port),
                "--http-public-host",
                PUBLIC_HOST,
            ],
            cwd=workspace,
            env={
                "AGENTCY_HOME": str(bridge_home),
                "AGENTCY_HTTP_TOKEN": ACCESS_TOKEN,
                "PATH": os.defpath,
            },
            stdin=subprocess.DEVNULL,
            stdout=log,
            stderr=subprocess.STDOUT,
        )
    try:
        deadline = time.monotonic() + TIMEOUT
        while True:
            try:
                socket.create_connection(("127.0.0.1", port), timeout=0.2).close()
                break
            except OSError:
                if bridge.poll() is not None or time.monotonic() >= deadline:
                    pytest.fail(f"HTTP bridge did not start:\n{log_path.read_text()}")
                time.sleep(0.05)
        yield f"http://127.0.0.1:{port}/mcp"
    finally:
        bridge.terminate()
        try:
            bridge.wait(timeout=5)
        except subprocess.TimeoutExpired:
            bridge.kill()
            bridge.wait(timeout=2)


@asynccontextmanager
async def connect_http(url: str) -> AsyncIterator[ClientSession]:
    """Initialize an MCP session over HTTP with the access token."""
    headers = {"Authorization": f"Bearer {ACCESS_TOKEN}"}
    async with (
        httpx2.AsyncClient(headers=headers, timeout=TIMEOUT) as http_client,
        streamable_http_client(url, http_client=http_client) as (reader, writer),
        ClientSession(reader, writer, read_timeout_seconds=TIMEOUT) as client,
    ):
        yield client


def test_http_client_joins_a_conversation_created_over_stdio(
    bridge_home: Path,  # noqa: F811 - pytest fixture argument
    http_bridge: str,
) -> None:
    """A remote chat shares the core and the workspace of the local chats."""

    async def join_and_post() -> None:
        workspace = bridge_home / "workspace"
        async with connect(bridge_home, workspace) as lead, connect_http(http_bridge) as remote:
            initialized = await remote.initialize()
            assert initialized.instructions is not None
            assert "Create and join conversations through this bridge." in initialized.instructions
            assert "same Agentcy core" in initialized.instructions
            assert "If your host offers the skills lead-conversation" in initialized.instructions

            created = await call(
                lead, "create_conversation", brief=BRIEF, your_name="Lead", invitees=["Remote"]
            )
            joined = await call(remote, "join_conversation", code=created["invitations"]["Remote"])
            assert joined["conversation"] == created["conversation"]
            assert joined["brief"] == BRIEF

            posted = await call(
                remote,
                "post_message",
                token=joined["token"],
                submission_id="hello",
                body="Joined over HTTP.",
                kind="note",
            )
            page = await call(lead, "read_messages", token=created["token"], wait_seconds=2)
            assert [(message["id"], message["label"]) for message in page["messages"]] == [
                (posted["message_id"], "Remote")
            ]

    asyncio.run(join_and_post())


def test_http_client_joins_from_another_folder_and_reads_only_its_own_history(
    bridge_home: Path,  # noqa: F811 - pytest fixture argument
    http_bridge: str,
) -> None:
    """A remote chat joins a conversation of another folder by its code, but tokenless
    closed-history reads over HTTP cover only the bridge's own folder."""
    workspace = bridge_home / "workspace"
    other = bridge_home / "other"
    other.mkdir()

    async def check() -> None:
        async with (
            connect(bridge_home, other) as foreign_lead,
            connect(bridge_home, workspace) as local_lead,
            connect_http(http_bridge) as remote,
        ):
            await remote.initialize()
            foreign = await call(
                foreign_lead,
                "create_conversation",
                brief="Other folder",
                your_name="Lead",
                invitees=["Remote"],
            )
            joined = await call(remote, "join_conversation", code=foreign["invitations"]["Remote"])
            assert joined["conversation"] == foreign["conversation"]
            await call(foreign_lead, "close_conversation", token=foreign["token"])

            local = await call(
                local_lead,
                "create_conversation",
                brief="Bridge folder",
                your_name="Lead",
                invitees=["Worker"],
            )
            await call(local_lead, "close_conversation", token=local["token"])

            listed = await call(remote, "list_closed_conversations")
            assert [
                (item["conversation"], item["directory"]) for item in listed["conversations"]
            ] == [(local["conversation"], os.path.realpath(workspace))]
            result = await remote.call_tool(
                "read_closed_conversation", {"conversation": foreign["conversation"]}
            )
            assert result.is_error
            assert "Unknown closed conversation" in str(result.content)
            result = await remote.call_tool(
                "export_conversation", {"conversation": foreign["conversation"]}
            )
            assert result.is_error
            assert "Unknown closed conversation" in str(result.content)
            exported = await call(remote, "export_conversation", conversation=local["conversation"])
            assert exported["conversation"] == local["conversation"]
            assert "conversation.md" in [item["path"] for item in exported["files"]]
            assert "references/transcript.md" not in [item["path"] for item in exported["files"]]

            local_list = await call(local_lead, "list_closed_conversations")
            assert {item["conversation"] for item in local_list["conversations"]} == {
                local["conversation"],
                foreign["conversation"],
            }

    asyncio.run(check())


def test_http_client_reads_files_but_cannot_share_them(
    bridge_home: Path,  # noqa: F811 - pytest fixture argument
    http_bridge: str,
    tmp_path: Path,
) -> None:
    """A remote chat has read_file but no share_file, and reads a file a local chat shared."""
    image = make_png(8, 8)
    source = tmp_path / "chart.png"
    source.write_bytes(image)

    async def check() -> None:
        workspace = bridge_home / "workspace"
        async with connect(bridge_home, workspace) as lead, connect_http(http_bridge) as remote:
            await remote.initialize()
            names = {tool.name for tool in (await remote.list_tools()).tools}
            assert "read_file" in names
            assert "share_file" not in names

            created = await call(
                lead, "create_conversation", brief=BRIEF, your_name="Lead", invitees=["Remote"]
            )
            joined = await call(remote, "join_conversation", code=created["invitations"]["Remote"])
            remote_token = joined["token"]
            try:
                refused = await remote.call_tool(
                    "share_file", {"token": remote_token, "path": str(source)}
                )
            except MCPError:
                pass
            else:
                assert refused.is_error, "share_file ran over HTTP"

            shared = await call(lead, "share_file", token=created["token"], path=str(source))
            await call(
                lead,
                "post_message",
                token=created["token"],
                submission_id="chart",
                body="The chart shows the spike at noon.",
                files=[shared["file_id"]],
            )
            page = await call(remote, "read_messages", token=remote_token, wait_seconds=2)
            assert page["messages"][-1]["files"] == [
                {
                    "id": shared["file_id"],
                    "name": "file.png",
                    "media_type": "image/png",
                    "size": len(image),
                }
            ]
            blocks = await call_blocks(
                remote, "read_file", token=remote_token, file_id=shared["file_id"]
            )
            assert [type(block) for block in blocks] == [TextContent, ImageContent]
            text_block, image_block = blocks
            assert isinstance(text_block, TextContent)
            assert isinstance(image_block, ImageContent)
            assert json.loads(text_block.text)["file_id"] == shared["file_id"]
            assert image_block.mime_type == "image/png"
            assert base64.b64decode(image_block.data) == image

    asyncio.run(check())


@pytest.mark.parametrize(
    "authorization", [None, "Bearer wrong-token-" + "0" * 32, f"Basic {ACCESS_TOKEN}"]
)
def test_http_request_without_the_access_token_gets_401(
    http_bridge: str, authorization: str | None
) -> None:
    """A caller without the access token gets no MCP session."""
    headers = {"Accept": MCP_HEADERS["Accept"]}
    if authorization is not None:
        headers["Authorization"] = authorization

    response = httpx2.post(http_bridge, json=INITIALIZE, headers=headers, timeout=TIMEOUT)

    assert response.status_code == 401
    assert response.text == "Unauthorized"
    assert "mcp-session-id" not in response.headers


@pytest.mark.parametrize(("host", "status"), [(PUBLIC_HOST, 200), ("attacker.example.net", 421)])
def test_http_bridge_accepts_only_the_configured_public_host(
    http_bridge: str, host: str, status: int
) -> None:
    """A valid token does not help a request that arrives under an unknown host name."""
    response = httpx2.post(
        http_bridge, json=INITIALIZE, headers={**MCP_HEADERS, "Host": host}, timeout=TIMEOUT
    )

    assert response.status_code == status
