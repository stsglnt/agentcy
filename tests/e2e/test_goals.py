"""End-to-end MCP test for team goals and member goals."""

import asyncio
from pathlib import Path

# pytest registers the imported bridge_home fixture for this module.
from test_stdio_conversation import (
    assert_tool_error,
    bridge_home,  # noqa: F401
    call,
    connect,
)


def test_lead_sets_goals_and_worker_reads_them(bridge_home: Path) -> None:  # noqa: F811
    """A lead sets goals, a worker sees them, a worker cannot set one, and status shows a met goal."""
    workspace = bridge_home / "workspace"
    workspace.mkdir()

    async def exercise_goals() -> None:
        async with (
            connect(bridge_home, workspace) as lead,
            connect(bridge_home, workspace) as worker,
        ):
            created = await call(
                lead,
                "create_conversation",
                brief="Goal: ship the retry fix.",
                your_name="Lead",
                invitees=["Worker"],
            )
            lead_token = created["token"]

            team = await call(lead, "set_goal", token=lead_token, text="Ship the retry fix")
            assert team["goal"]["text"] == "Ship the retry fix"
            assert team["goal"]["state"] == "active"
            assert "member" not in team["goal"]
            mine = await call(
                lead, "set_goal", token=lead_token, member="Worker", text="Own the retry tests"
            )
            assert mine["goal"]["member"] == "Worker"

            joined = await call(worker, "join_conversation", code=created["invitations"]["Worker"])
            worker_token = joined["token"]
            assert joined["goals"]["team"]["text"] == "Ship the retry fix"
            assert joined["goals"]["mine"]["text"] == "Own the retry tests"
            assert joined["goals"]["team"]["message"] == team["message_id"]

            read = await call(worker, "read_messages", token=worker_token)
            assert read["goals"] == joined["goals"]

            await assert_tool_error(
                worker,
                "set_goal",
                "Only a lead, co-lead or the human can set goals",
                token=worker_token,
                text="Take over the project",
            )

            met = await call(
                lead, "set_goal", token=lead_token, text="Ship the retry fix", state="met"
            )
            assert met["goal"]["state"] == "met"
            status = await call(lead, "conversation_status", token=lead_token)
            assert status["goal"] == "Ship the retry fix"
            assert status["goal_state"] == "met"

    asyncio.run(exercise_goals())
