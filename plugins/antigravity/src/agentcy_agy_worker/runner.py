"""Detached fresh-run worker process powered by the Google Antigravity Python SDK."""

import asyncio
import json
import logging
import os
import signal
import sys
from dataclasses import dataclass
from pathlib import Path
from typing import Any

from agentcy_agy_worker.contract import clamp_tokens
from agentcy_agy_worker.state import RunRecord, read_record, resolve_state_dir, write_record

LOGGER = logging.getLogger(__name__)

WORKER_SYSTEM_INSTRUCTIONS = (
    "You are a fresh read-only worker in an agentcy MCP conversation. "
    "Call join_conversation first, read the brief and messages, complete your assigned tasks "
    "with checkable file:line evidence, and follow the next field returned by read_messages "
    "until next tells you to stop or the conversation closes. "
    "Never attempt to edit files, commit changes, or reveal credentials."
)

WORKER_INITIAL_PROMPT = (
    "Call join_conversation on the agentcy MCP server now, follow the brief and any assigned "
    "tasks, and continue listening with read_messages until next instructs you to stop."
)


@dataclass(frozen=True)
class LaunchConfig:
    """In-memory launch parameters received over stdin. Never persisted to disk."""

    workspace: str
    bridge_home: str
    agentcy_bin: str
    join_code: str
    model: str
    timeout_seconds: int


@dataclass(frozen=True)
class UsageCounters:
    """Normalized token usage extracted from an Antigravity SDK response."""

    input_tokens: int | None = None
    output_tokens: int | None = None
    cache_read_tokens: int | None = None
    cache_creation_tokens: int | None = None


def extract_usage(response: Any) -> UsageCounters:
    """Extract optional token counters from an Antigravity SDK response object."""
    meta = getattr(response, "usage_metadata", None)
    if meta is None:
        return UsageCounters()
    getter = meta.get if isinstance(meta, dict) else lambda k: getattr(meta, k, None)
    prompt = _as_int(getter("prompt_token_count") or getter("input_tokens"))
    cached = _as_int(getter("cached_content_token_count") or getter("cache_read_tokens"))
    output = _as_int(getter("candidates_token_count") or getter("output_tokens"))
    cache_write = _as_int(getter("cache_creation_tokens"))
    if prompt is not None and cached is not None:
        prompt = max(0, prompt - cached)
    return UsageCounters(
        input_tokens=clamp_tokens(prompt),
        output_tokens=clamp_tokens(output),
        cache_read_tokens=clamp_tokens(cached),
        cache_creation_tokens=clamp_tokens(cache_write),
    )


def _as_int(value: Any) -> int | None:
    """Return an integer when value is a non-bool int, else None."""
    if isinstance(value, bool) or not isinstance(value, int):
        return None
    return value


async def run_antigravity_agent(config: LaunchConfig) -> UsageCounters:
    """Launch a read-only Antigravity Agent wired to `agentcy fresh-worker`."""
    from google.antigravity import Agent, LocalAgentConfig
    from google.antigravity.types import McpStdioServer

    # Omit write CapabilitiesConfig so LocalAgentConfig stays in its default read-only mode.
    agent_config = LocalAgentConfig(
        model=config.model,
        workspaces=[config.workspace],
        system_instructions=WORKER_SYSTEM_INSTRUCTIONS,
        mcp_servers=[
            McpStdioServer(
                name="agentcy",
                command=config.agentcy_bin,
                args=["fresh-worker", config.workspace],
                env={
                    "AGENTCY_HOME": config.bridge_home,
                    "AGENTCY_FRESH_JOIN_CODE": config.join_code,
                },
            )
        ],
    )
    async with Agent(agent_config) as agent:
        response = await agent.chat(WORKER_INITIAL_PROMPT)
        async for _ in response:
            pass
        return extract_usage(response)


def _read_launch_config() -> LaunchConfig:
    """Read the one-shot launch payload from stdin and immediately close stdin."""
    raw_text = sys.stdin.read()
    sys.stdin.close()
    payload = json.loads(raw_text)
    return LaunchConfig(
        workspace=payload["workspace"],
        bridge_home=payload["bridge_home"],
        agentcy_bin=payload["agentcy_bin"],
        join_code=payload["join_code"],
        model=payload["model"],
        timeout_seconds=int(payload["timeout_seconds"]),
    )


def _update_state(
    state_dir: Path,
    assignment_id: str,
    state: str,
    *,
    exit_code: int | None = None,
    usage: UsageCounters | None = None,
) -> None:
    """Update the persisted RunRecord while preserving PID/PGID/deadline."""
    current = read_record(state_dir, assignment_id) or RunRecord(state="starting")
    current.state = state  # type: ignore[assignment]
    if exit_code is not None:
        current.exit_code = exit_code
    if usage is not None:
        current.input_tokens = usage.input_tokens
        current.output_tokens = usage.output_tokens
        current.cache_read_tokens = usage.cache_read_tokens
        current.cache_creation_tokens = usage.cache_creation_tokens
    write_record(state_dir, assignment_id, current)


def main(argv: list[str] | None = None) -> int:
    """Run one detached assignment and persist its terminal state."""
    args = sys.argv[1:] if argv is None else argv
    if len(args) != 2:
        LOGGER.error("Usage: python -m agentcy_agy_worker.runner STATE_DIR ASSIGNMENT_ID")
        return 2

    state_dir = resolve_state_dir(Path(args[0]))
    assignment_id = args[1]
    config = _read_launch_config()

    def _handle_sigterm(_signum: int, _frame: Any) -> None:
        _update_state(state_dir, assignment_id, "cancelled", exit_code=-signal.SIGTERM)
        raise SystemExit(143)

    signal.signal(signal.SIGTERM, _handle_sigterm)
    _update_state(state_dir, assignment_id, "running")

    try:
        usage = asyncio.run(
            asyncio.wait_for(run_antigravity_agent(config), timeout=config.timeout_seconds)
        )
    except TimeoutError:
        _update_state(state_dir, assignment_id, "timed_out", exit_code=124)
        return 124
    except SystemExit:
        raise
    except Exception:
        LOGGER.exception("Antigravity worker failed for assignment %s", assignment_id)
        _update_state(state_dir, assignment_id, "failed", exit_code=1)
        return 1

    _update_state(state_dir, assignment_id, "finished", exit_code=0, usage=usage)
    return 0


if __name__ == "__main__":
    os.umask(0o077)
    raise SystemExit(main())
