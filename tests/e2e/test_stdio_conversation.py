"""Exercise the installed stdio bridge with independent clients and a real socket core."""

import asyncio
import base64
import json
import os
import stat
import struct
import subprocess
import time
import zlib
from collections.abc import AsyncIterator, Iterator
from contextlib import asynccontextmanager
from pathlib import Path
from tempfile import TemporaryDirectory
from typing import Any

import pytest
from entry_points import core_command, shim_command
from mcp import ClientSession, StdioServerParameters
from mcp.client.stdio import stdio_client
from mcp.types import ContentBlock, ImageContent, TextContent

TIMEOUT = 10
BRIEF = "Check the retry behavior"
SUMMARY = "The worker verified the retry behavior."
FOLLOW_UP = "The lead confirmed the result against the brief."


@pytest.fixture
def bridge_home() -> Iterator[Path]:
    """Run and reap a test-owned core in a short, private Unix socket directory."""
    # A pytest base temp directory can exceed the Unix socket path limit on macOS.
    with TemporaryDirectory(prefix="agentcy-e2e-", dir="/tmp") as directory:
        home = Path(directory)
        socket_path = home / "core.sock"
        log_path = home / "core.log"
        with log_path.open("w") as log:
            # The test starts the configured core with an argument list and no shell.
            # nosemgrep: dangerous-subprocess-use-audit
            core = subprocess.Popen(  # noqa: S603
                core_command(),
                cwd=home,
                env={"AGENTCY_HOME": directory, "PATH": os.defpath},
                stdin=subprocess.DEVNULL,
                stdout=log,
                stderr=subprocess.STDOUT,
            )
        try:
            deadline = time.monotonic() + TIMEOUT
            while not socket_path.exists():
                if core.poll() is not None or time.monotonic() >= deadline:
                    pytest.fail(f"Test core did not start:\n{log_path.read_text()}")
                time.sleep(0.02)
            yield home
        finally:
            core.terminate()
            try:
                core.wait(timeout=2)
            except subprocess.TimeoutExpired:
                core.kill()
                core.wait(timeout=2)


@asynccontextmanager
async def connect(home: Path, workspace: Path) -> AsyncIterator[ClientSession]:
    """Start and initialize one installed CLI shim through the MCP SDK."""
    parameters = StdioServerParameters(
        command=shim_command(),
        args=[],
        env={"AGENTCY_HOME": str(home), "PATH": os.defpath},
        cwd=workspace,
    )
    async with (
        stdio_client(parameters) as (reader, writer),
        ClientSession(reader, writer, read_timeout_seconds=TIMEOUT) as client,
    ):
        await client.initialize()
        yield client


async def call(client: ClientSession, tool: str, **arguments: Any) -> dict[str, Any]:
    """Decode the bridge's JSON result from MCP text content."""
    result = await client.call_tool(tool, arguments)
    assert not result.is_error, f"{tool} failed: {result.content}"
    assert len(result.content) == 1
    content = result.content[0]
    assert isinstance(content, TextContent)
    payload = json.loads(content.text)
    assert isinstance(payload, dict)
    return payload


async def call_blocks(client: ClientSession, tool: str, **arguments: Any) -> list[ContentBlock]:
    """Return every content block of a successful tool result."""
    result = await client.call_tool(tool, arguments)
    assert not result.is_error, f"{tool} failed: {result.content}"
    return list(result.content)


async def assert_tool_error(
    client: ClientSession, tool: str, expected: str, **arguments: Any
) -> None:
    """Check the MCP error flag and the public rejection message."""
    result = await client.call_tool(tool, arguments)
    assert result.is_error, f"{tool} accepted a call that should fail"
    assert any(
        isinstance(content, TextContent) and expected in content.text for content in result.content
    ), result.content


async def exchange_task(
    lead: ClientSession, worker: ClientSession, lead_token: str, worker_token: str
) -> tuple[int, int]:
    """Assign one task, read it on the worker, and retry the worker's completion."""
    task = await call(
        lead,
        "post_message",
        token=lead_token,
        submission_id="task",
        body="Check retry handling.",
        kind="task",
        due_minutes=30,
        to="Worker",
    )
    task_id = task["message_id"]
    page = await call(worker, "read_messages", token=worker_token, wait_seconds=2)
    assert page["messages"] == [
        {
            "id": task_id,
            "label": "Lead",
            "body": "Check retry handling.",
            "kind": "task",
            "to": "Worker",
            "due_minutes": 30,
        }
    ]
    assert page["cursor"] == task_id

    completion = {
        "token": worker_token,
        "body": "The retry check passed.",
        "kind": "done",
        "reply_to": task_id,
    }
    posted = await call(worker, "post_message", submission_id="done", **completion)
    assert await call(worker, "post_message", submission_id="done", **completion) == posted
    assert await call(worker, "post_message", submission_id="done-retry", **completion) == posted

    page = await call(lead, "read_messages", token=lead_token, after=task_id)
    done_id = posted["message_id"]
    assert page["messages"] == [
        {
            "id": done_id,
            "label": "Worker",
            "body": completion["body"],
            "kind": "done",
            "reply_to": task_id,
        }
    ]
    assert page["cursor"] == done_id
    return task_id, done_id


async def complete_conversation(home: Path, workspace: Path) -> None:
    """Drive the full conversation across shims, including a worker reconnect."""
    async with connect(home, workspace) as lead:
        created = await call(
            lead, "create_conversation", brief=BRIEF, your_name="Lead", invitees=["Worker", "Late"]
        )
        lead_token = created["token"]
        code = created["invitations"]["Worker"]
        async with connect(home, workspace) as worker:
            joined = await call(worker, "join_conversation", code=code)
            assert joined["conversation"] == created["conversation"]
            assert joined["brief"] == BRIEF
            assert joined["role"] == "worker"
            worker_token = joined["token"]
            await assert_tool_error(
                worker, "join_conversation", "Invitation slot already taken: Worker", code=code
            )
            await assert_tool_error(
                worker, "close_conversation", "Only a lead or co-lead", token=worker_token
            )
            worker_cursor, done_id = await exchange_task(lead, worker, lead_token, worker_token)

        follow_up = await call(
            lead, "post_message", token=lead_token, submission_id="follow-up", body=FOLLOW_UP
        )
        follow_up_id = follow_up["message_id"]
        async with connect(home, workspace) as reconnected:
            page = await call(reconnected, "read_messages", token=worker_token, after=worker_cursor)
            assert page["messages"] == [{"id": follow_up_id, "label": "Lead", "body": FOLLOW_UP}]
            assert page["cursor"] == follow_up_id

            assert await call(lead, "close_conversation", token=lead_token, summary=SUMMARY) == {
                "closed": True
            }
            closed = await call(
                reconnected, "read_messages", token=worker_token, after=page["cursor"]
            )
            assert closed["closed"] is True
            assert closed["messages"] == [
                {"id": closed["cursor"], "label": "Lead", "body": SUMMARY}
            ]
            transcript = await call(reconnected, "read_messages", token=worker_token)
            assert transcript["brief"] == BRIEF
            assert transcript["closed"] is True
            assert transcript["more"] is False
            assert [message["id"] for message in transcript["messages"]] == [
                worker_cursor,
                done_id,
                follow_up_id,
                closed["cursor"],
            ]
            await assert_tool_error(
                reconnected,
                "post_message",
                "Conversation is closed",
                token=worker_token,
                submission_id="late",
                body="A late note.",
            )
            await assert_tool_error(
                reconnected,
                "join_conversation",
                "Invalid or expired invitation",
                code=created["invitations"]["Late"],
            )
            await assert_tool_error(
                reconnected,
                "reopen_conversation",
                "Only a lead or co-lead can reopen the conversation",
                token=worker_token,
            )
            assert await call(
                lead,
                "reopen_conversation",
                token=lead_token,
                note="Reopened for one more check.",
            ) == {"reopened": True}
            # Repeating reopen is idempotent and must not duplicate the note.
            assert await call(
                lead,
                "reopen_conversation",
                token=lead_token,
                note="Duplicate note should be ignored.",
            ) == {"reopened": True}
            # Previously expired unused invitations remain expired after reopen.
            await assert_tool_error(
                reconnected,
                "join_conversation",
                "Invalid or expired invitation",
                code=created["invitations"]["Late"],
            )
            resumed = await call(
                reconnected,
                "post_message",
                token=worker_token,
                submission_id="after-reopen",
                body="Back online after reopen.",
            )
            after_reopen = await call(
                lead, "read_messages", token=lead_token, after=closed["cursor"]
            )
            assert [message["body"] for message in after_reopen["messages"]] == [
                "Back online after reopen.",
            ]
            assert after_reopen["cursor"] == resumed["message_id"]
            worker_seen = await call(
                reconnected, "read_messages", token=worker_token, after=closed["cursor"]
            )
            assert [message["body"] for message in worker_seen["messages"]] == [
                "Reopened for one more check.",
            ]
            assert await call(lead, "close_conversation", token=lead_token) == {"closed": True}


def test_conversation_lifecycle(bridge_home: Path) -> None:
    """Exchange, deduplicate, resume and close messages across real processes."""
    workspace = bridge_home / "workspace"
    workspace.mkdir()
    asyncio.run(complete_conversation(bridge_home, workspace))
    (database,) = (bridge_home / "stores").glob("*.sqlite3")
    socket_path = bridge_home / "core.sock"
    assert stat.S_IMODE(bridge_home.stat().st_mode) == 0o700
    assert stat.S_IMODE(database.parent.stat().st_mode) == 0o700
    assert socket_path.is_socket()
    assert stat.S_IMODE(socket_path.stat().st_mode) == 0o600
    assert stat.S_IMODE(database.stat().st_mode) == 0o600


def test_chat_in_another_folder_joins_and_reads(bridge_home: Path) -> None:
    """A chat started in another folder joins with the code and reads with the token."""
    first = bridge_home / "first"
    second = bridge_home / "second"
    first.mkdir()
    second.mkdir()

    async def check_other_folder() -> None:
        """Create in one folder, then join, post and read through a shim in another."""
        async with connect(bridge_home, first) as lead, connect(bridge_home, second) as foreign:
            created = await call(
                lead, "create_conversation", brief=BRIEF, your_name="Lead", invitees=["Worker"]
            )
            await assert_tool_error(lead, "read_messages", "token")
            joined = await call(foreign, "join_conversation", code=created["invitations"]["Worker"])
            assert joined["conversation"] == created["conversation"]
            await call(
                foreign,
                "post_message",
                token=joined["token"],
                submission_id="hello",
                body="Hello from the other folder",
            )
            page = await call(foreign, "read_messages", token=created["token"])
            bodies = [message["body"] for message in page["messages"]]
            assert "Hello from the other folder" in bodies

    asyncio.run(check_other_folder())


def test_closed_history_from_another_folder_shows_the_folder(bridge_home: Path) -> None:
    """A chat in another folder lists and reads a closed conversation with its folder."""
    first = bridge_home / "first"
    second = bridge_home / "second"
    first.mkdir()
    second.mkdir()

    async def check() -> None:
        async with connect(bridge_home, first) as lead, connect(bridge_home, second) as reader:
            created = await call(
                lead, "create_conversation", brief=BRIEF, your_name="Lead", invitees=["Worker"]
            )
            open_list = await call(reader, "list_closed_conversations")
            assert open_list["conversations"] == []
            await call(lead, "close_conversation", token=created["token"], summary=SUMMARY)

            listed = await call(reader, "list_closed_conversations")
            assert [
                (item["conversation"], item["directory"]) for item in listed["conversations"]
            ] == [(created["conversation"], os.path.realpath(first))]
            record = await call(
                reader, "read_closed_conversation", conversation=created["conversation"]
            )
            assert record["brief"] == BRIEF
            assert record["directory"] == os.path.realpath(first)
            assert [message["body"] for message in record["messages"]] == [SUMMARY]

    asyncio.run(check())


async def wait_for_member_flag(
    client: ClientSession, token: str, member: str, flag: str, expected: bool
) -> dict[str, Any]:
    """Poll conversation_status until a member's live presence flag reaches expected."""
    deadline = time.monotonic() + 5.0
    while time.monotonic() < deadline:
        status = await call(client, "conversation_status", token=token)
        entry = status["members"][member]
        if bool(entry.get(flag)) is expected:
            return status
        await asyncio.sleep(0.03)
    pytest.fail(f"{member}.{flag} did not become {expected}")


def test_ping_and_live_presence(bridge_home: Path) -> None:
    """Probe a live MCP shim session, wake a waiting read out-of-band, and detect disconnect."""
    workspace = bridge_home / "ping-workspace"
    workspace.mkdir()

    async def exercise_ping_and_presence() -> None:
        """Drive session probes and out-of-band wake across independent stdio shims."""
        async with connect(bridge_home, workspace) as lead:
            created = await call(
                lead, "create_conversation", brief=BRIEF, your_name="Lead", invitees=["Worker"]
            )
            lead_token = created["token"]
            before_join = await call(lead, "ping_participant", token=lead_token, name="Worker")
            assert before_join["status"] == "not_joined"
            assert before_join["woke"] is False

            async with connect(bridge_home, workspace) as worker:
                joined = await call(
                    worker, "join_conversation", code=created["invitations"]["Worker"]
                )
                worker_token = joined["token"]
                await wait_for_member_flag(lead, lead_token, "Worker", "connected", True)

                probe = await call(lead, "ping_participant", token=lead_token, name="Worker")
                assert probe["status"] == "connected"
                assert probe["connected"] is True
                assert probe["listening"] is False
                assert probe["woke"] is False
                assert isinstance(probe["ping_rtt_ms"], int)
                assert probe["ping_rtt_ms"] >= 0

                listen_task = asyncio.create_task(
                    call(worker, "read_messages", token=worker_token, wait_seconds=45)
                )
                await wait_for_member_flag(lead, lead_token, "Worker", "listening", True)

                started = time.monotonic()
                woken = await call(lead, "ping_participant", token=lead_token, name="Worker")
                woke_read = await listen_task
                elapsed = time.monotonic() - started

                assert woken["status"] == "woken"
                assert woken["woke"] is True
                assert woken["listening"] is True
                assert woken["connected"] is True
                assert elapsed < 5.0
                assert woke_read["messages"] == []
                assert "Ping received" in woke_read["next"]

            await wait_for_member_flag(lead, lead_token, "Worker", "connected", False)
            disconnected = await call(lead, "ping_participant", token=lead_token, name="Worker")
            assert disconnected["status"] == "disconnected"
            assert disconnected["connected"] is False

            transcript = await call(lead, "read_messages", token=lead_token)
            assert transcript["messages"] == []

    asyncio.run(exercise_ping_and_presence())


def make_png(width: int, height: int) -> bytes:
    """Encode a solid red RGB PNG with the standard library only."""

    def chunk(kind: bytes, data: bytes) -> bytes:
        checksum = zlib.crc32(kind + data) & 0xFFFFFFFF
        return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", checksum)

    header = struct.pack(">IIBBBBB", width, height, 8, 2, 0, 0, 0)
    rows = b"".join(b"\x00" + b"\xff\x00\x00" * width for _ in range(height))
    return (
        b"\x89PNG\r\n\x1a\n"
        + chunk(b"IHDR", header)
        + chunk(b"IDAT", zlib.compress(rows))
        + chunk(b"IEND", b"")
    )


def stored_blobs(home: Path) -> list[Path]:
    """List the stored shared files of a core home, without uploads in progress."""
    return sorted(path for path in (home / "files").iterdir() if path.is_file())


async def start_pair(lead: ClientSession, worker: ClientSession) -> tuple[dict[str, Any], str, str]:
    """Create a conversation with one worker and return it with both tokens."""
    created = await call(
        lead, "create_conversation", brief=BRIEF, your_name="Lead", invitees=["Worker"]
    )
    joined = await call(worker, "join_conversation", code=created["invitations"]["Worker"])
    return created, created["token"], joined["token"]


def test_shared_image_reaches_another_member_and_close_removes_it(
    bridge_home: Path, tmp_path: Path
) -> None:
    """A worker shares a PNG, the lead reads it as an image block, and close deletes it."""
    workspace = bridge_home / "workspace"
    workspace.mkdir()
    image = make_png(40, 30)
    source = tmp_path / "screenshot.png"
    source.write_bytes(image)

    async def exchange_image() -> None:
        async with (
            connect(bridge_home, workspace) as lead,
            connect(bridge_home, workspace) as worker,
        ):
            _, lead_token, worker_token = await start_pair(lead, worker)
            shared = await call(
                worker, "share_file", token=worker_token, path=str(source), name="red.png"
            )
            file_id = shared["file_id"]
            metadata = {
                "file_id": file_id,
                "name": "red.png",
                "media_type": "image/png",
                "size": len(image),
            }
            assert shared == metadata
            (blob,) = stored_blobs(bridge_home)
            assert stat.S_IMODE(blob.stat().st_mode) == 0o400
            assert stat.S_IMODE((bridge_home / "files").stat().st_mode) == 0o700

            posted = await call(
                worker,
                "post_message",
                token=worker_token,
                submission_id="image",
                body="The red square is the broken icon.",
                files=[file_id],
            )
            page = await call(lead, "read_messages", token=lead_token, wait_seconds=2)
            assert page["messages"] == [
                {
                    "id": posted["message_id"],
                    "label": "Worker",
                    "body": "The red square is the broken icon.",
                    "files": [
                        {
                            "id": file_id,
                            "name": "red.png",
                            "media_type": "image/png",
                            "size": len(image),
                        }
                    ],
                }
            ]

            blocks = await call_blocks(lead, "read_file", token=lead_token, file_id=file_id)
            assert [type(block) for block in blocks] == [TextContent, ImageContent]
            text_block, image_block = blocks
            assert isinstance(text_block, TextContent)
            assert isinstance(image_block, ImageContent)
            assert json.loads(text_block.text) == metadata
            assert image_block.mime_type == "image/png"
            assert base64.b64decode(image_block.data) == image

            assert await call(lead, "close_conversation", token=lead_token, summary=SUMMARY) == {
                "closed": True
            }
            await assert_tool_error(
                lead, "read_file", f"File #{file_id} expired", token=lead_token, file_id=file_id
            )
            assert stored_blobs(bridge_home) == []

    asyncio.run(exchange_image())


def test_long_text_file_is_read_in_pages(bridge_home: Path, tmp_path: Path) -> None:
    """A text file longer than one page comes back whole when read from each next_offset."""
    workspace = bridge_home / "workspace"
    workspace.mkdir()
    text = "".join(f"line {number:05d}: café latency is fine\n" for number in range(2000))
    source = tmp_path / "build.log"
    source.write_text(text, encoding="utf-8")

    async def read_pages() -> None:
        async with (
            connect(bridge_home, workspace) as lead,
            connect(bridge_home, workspace) as worker,
        ):
            _, lead_token, worker_token = await start_pair(lead, worker)
            shared = await call(worker, "share_file", token=worker_token, path=str(source))
            assert shared["media_type"] == "text/plain"
            assert shared["size"] == len(text.encode())
            assert shared["name"] == "file.txt"
            await call(
                worker,
                "post_message",
                token=worker_token,
                submission_id="log",
                body="The build log; look at the latency lines.",
                files=[shared["file_id"]],
            )

            pages: list[str] = []
            offset = 0
            while True:
                page = await call(
                    lead, "read_file", token=lead_token, file_id=shared["file_id"], offset=offset
                )
                assert page["offset"] == offset
                pages.append(page["text"])
                if "next_offset" not in page:
                    break
                assert page["next_offset"] > offset
                offset = page["next_offset"]
            assert len(pages) > 1
            assert "".join(pages) == text

    asyncio.run(read_pages())


def test_share_file_refuses_unsafe_sources(bridge_home: Path, tmp_path: Path) -> None:
    """Relative paths, symbolic links and files inside the agentcy home are refused."""
    workspace = bridge_home / "workspace"
    workspace.mkdir()
    target = tmp_path / "notes.txt"
    target.write_text("plain notes\n", encoding="utf-8")
    link = tmp_path / "link.txt"
    link.symlink_to(target)
    inside_home = workspace / "inside.txt"
    inside_home.write_text("inside the home\n", encoding="utf-8")

    async def refuse() -> None:
        async with (
            connect(bridge_home, workspace) as lead,
            connect(bridge_home, workspace) as worker,
        ):
            _, _, worker_token = await start_pair(lead, worker)
            await assert_tool_error(
                worker, "share_file", "Path must be absolute", token=worker_token, path="notes.txt"
            )
            await assert_tool_error(
                worker,
                "share_file",
                "Path is a symbolic link; share the file it points to",
                token=worker_token,
                path=str(link),
            )
            await assert_tool_error(
                worker,
                "share_file",
                "Files inside the agentcy home cannot be shared",
                token=worker_token,
                path=str(inside_home),
            )
            await assert_tool_error(
                worker,
                "share_file",
                "Path is not a regular file",
                token=worker_token,
                path=str(tmp_path),
            )
            assert stored_blobs(bridge_home) == []

    asyncio.run(refuse())
