"""End-to-end MCP tests for isolated conversations, pool tasks, and supersedes compaction."""

import asyncio
from pathlib import Path
from typing import Any

# pytest registers the imported bridge_home fixture for this module.
from test_stdio_conversation import (
    assert_tool_error,
    bridge_home,  # noqa: F401
    call,
    connect,
)


async def _verify_pool_task_claiming(
    lead: Any, w1: Any, w2: Any, tokens: tuple[str, str, str]
) -> int:
    """Verify unassigned pool tasks can be claimed atomically by one worker only."""
    lead_tok, w1_tok, w2_tok = tokens
    pool_task = await call(
        lead,
        "post_message",
        token=lead_tok,
        submission_id="pool-task-1",
        body="Audit token expiration behavior.",
        kind="task",
        due_minutes=20,
    )
    task_id = pool_task["message_id"]

    status_before = await call(lead, "conversation_status", token=lead_tok)
    assert status_before["isolated"] is True
    assert [t["id"] for t in status_before["unassigned_tasks"]] == [task_id]

    claimed = await call(w1, "claim_task", token=w1_tok, submission_id="worker-claim")
    assert claimed["claimed"] is True
    assert claimed["task_id"] == task_id
    assert claimed["owner"] == "Worker1"

    assert claimed == await call(w1, "claim_task", token=w1_tok, submission_id="worker-claim")

    # Second worker cannot claim an already-claimed pool task.
    await assert_tool_error(
        w2, "claim_task", "already claimed", token=w2_tok, submission_id="specific", task_id=task_id
    )
    await assert_tool_error(
        w2, "claim_task", "No open unassigned tasks", token=w2_tok, submission_id="next"
    )
    return task_id


async def _verify_isolation_and_supersedes(
    lead: Any, w1: Any, w2: Any, tokens: tuple[str, str, str]
) -> None:
    """Verify peer-to-peer chat is blocked, worker reads stay isolated, and supersedes compacts."""
    lead_tok, w1_tok, w2_tok = tokens

    # Worker-to-worker peer spam is rejected in isolated mode.
    await assert_tool_error(
        w1,
        "post_message",
        "Isolated conversations",
        token=w1_tok,
        submission_id="peer-spam",
        body="Hey Worker2 check this out",
        to="Worker2",
    )

    # Worker1 posts a draft note to Lead, then supersedes it with an updated note.
    draft = await call(
        w1,
        "post_message",
        token=w1_tok,
        submission_id="w1-draft",
        body="Draft note to be superseded.",
        to="Lead",
    )
    replacement = await call(
        w1,
        "post_message",
        token=w1_tok,
        submission_id="w1-final",
        body="Final compacted note.",
        to="Lead",
        supersedes=draft["message_id"],
    )

    # Lead catch-up read sees only the replacement, omitting the superseded draft.
    lead_page = await call(lead, "read_messages", token=lead_tok, after=draft["message_id"] - 1)
    lead_ids = [m["id"] for m in lead_page["messages"]]
    assert draft["message_id"] not in lead_ids
    assert replacement["message_id"] in lead_ids

    # Worker2 cannot see Worker1's messages to Lead at all.
    w2_page = await call(w2, "read_messages", token=w2_tok)
    w2_bodies = [m["body"] for m in w2_page["messages"]]
    assert "Draft note to be superseded." not in w2_bodies
    assert "Final compacted note." not in w2_bodies


def test_isolated_conversation_pool_tasks_and_supersedes(bridge_home: Path) -> None:  # noqa: F811
    """Exercise isolated mode, peer-chat rejection, atomic pool claim_task, and supersedes."""
    workspace = bridge_home / "workspace"
    workspace.mkdir()

    async def exercise_isolated() -> None:
        async with (
            connect(bridge_home, workspace) as lead,
            connect(bridge_home, workspace) as w1,
            connect(bridge_home, workspace) as w2,
        ):
            created = await call(
                lead,
                "create_conversation",
                brief="Isolated parallel audit",
                your_name="Lead",
                invitees=["Worker1", "Worker2"],
                isolated=True,
            )
            assert created["isolated"] is True
            lead_tok = created["token"]
            w1_joined = await call(w1, "join_conversation", code=created["invitations"]["Worker1"])
            w2_joined = await call(w2, "join_conversation", code=created["invitations"]["Worker2"])
            tokens = (lead_tok, w1_joined["token"], w2_joined["token"])

            task_id = await _verify_pool_task_claiming(lead, w1, w2, tokens)
            await _verify_isolation_and_supersedes(lead, w1, w2, tokens)

            # Worker1 finishes its claimed pool task cleanly.
            done = await call(
                w1,
                "post_message",
                token=w1_joined["token"],
                submission_id="pool-done",
                body="Completed token audit.",
                kind="done",
                reply_to=task_id,
            )
            assert done["message_id"] > task_id
            assert await call(lead, "close_conversation", token=lead_tok) == {"closed": True}

    asyncio.run(exercise_isolated())
