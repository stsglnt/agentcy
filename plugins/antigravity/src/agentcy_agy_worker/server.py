"""MCP stdio server implementing agentcy's fresh-runs v1 plugin contract."""

import json
import os
import subprocess
import sys
import time
from collections.abc import Callable
from pathlib import Path

from mcp.server.mcpserver import MCPServer

from agentcy_agy_worker.contract import (
    TERMINAL_STATES,
    AssignmentId,
    Capabilities,
    CostCap,
    RunResult,
    Timeout,
    TokenCap,
)
from agentcy_agy_worker.state import (
    RunRecord,
    process_alive,
    read_record,
    resolve_state_dir,
    terminate_group,
    write_record,
)

Launcher = Callable[[Path, str, dict[str, object]], tuple[int, int]]


def _validate_existing_dir(raw_path: str, label: str) -> str:
    """Ensure a path argument is absolute and points to an existing directory."""
    path = Path(raw_path)
    if not path.is_absolute() or not path.is_dir():
        raise ValueError(f"{label} must be an existing absolute directory")
    return str(path.resolve())


def _resolve_agentcy_bin() -> str:
    """Resolve and validate the agentcy binary path passed in AGENTCY_BIN."""
    raw = os.getenv("AGENTCY_BIN", "")
    path = Path(raw)
    if not raw or not path.is_absolute() or not os.access(path, os.X_OK):
        raise ValueError("AGENTCY_BIN must point to an executable absolute path")
    return str(path)


def _spawn_detached_runner(
    state_dir: Path,
    assignment_id: str,
    payload: dict[str, object],
) -> tuple[int, int]:
    """Spawn runner.py in its own session and pass launch config (including join_code) via stdin."""
    cmd = [sys.executable, "-m", "agentcy_agy_worker.runner", str(state_dir), assignment_id]
    proc = subprocess.Popen(  # noqa: S603
        cmd,
        stdin=subprocess.PIPE,
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
        start_new_session=True,
        close_fds=True,
    )
    if proc.stdin is None:
        raise RuntimeError("Failed to open runner stdin pipe")
    proc.stdin.write(json.dumps(payload).encode("utf-8"))
    proc.stdin.close()
    return proc.pid, os.getpgid(proc.pid)


class PluginService:
    """Core logic behind the fresh-runs v1 MCP tools, injectable for testing."""

    def __init__(
        self,
        *,
        state_dir: Path | None = None,
        launcher: Launcher = _spawn_detached_runner,
        clock: Callable[[], float] = time.time,
        is_alive: Callable[[int | None], bool] = process_alive,
        killer: Callable[[int | None], None] = terminate_group,
        agentcy_bin_resolver: Callable[[], str] = _resolve_agentcy_bin,
    ) -> None:
        self._state_dir = state_dir
        self._launcher = launcher
        self._clock = clock
        self._is_alive = is_alive
        self._killer = killer
        self._agentcy_bin_resolver = agentcy_bin_resolver

    def _dir(self) -> Path:
        return resolve_state_dir(self._state_dir)

    def capabilities(self) -> Capabilities:
        """Declare contract version 1; telemetry is reported, hard caps are not enforced."""
        return Capabilities(version=1, token_cap=False, cost_cap=False)

    def start(
        self,
        assignment_id: str,
        workspace: str,
        bridge_home: str,
        join_code: str,
        model: str,
        timeout_seconds: int,
        token_cap: int | None = None,
        cost_cap_microusd: int | None = None,
    ) -> RunResult:
        """Launch a detached read-only Antigravity worker once per assignment ID."""
        del token_cap, cost_cap_microusd
        directory = self._dir()
        if read_record(directory, assignment_id) is not None:
            return self.inspect(assignment_id)

        resolved_workspace = _validate_existing_dir(workspace, "workspace")
        resolved_bridge = _validate_existing_dir(bridge_home, "bridge_home")
        agentcy_bin = self._agentcy_bin_resolver()

        deadline = self._clock() + timeout_seconds
        write_record(
            directory,
            assignment_id,
            RunRecord(state="starting", deadline_epoch=deadline),
        )
        payload: dict[str, object] = {
            "workspace": resolved_workspace,
            "bridge_home": resolved_bridge,
            "agentcy_bin": agentcy_bin,
            "join_code": join_code,
            "model": model,
            "timeout_seconds": timeout_seconds,
        }
        try:
            pid, pgid = self._launcher(directory, assignment_id, payload)
        except Exception:
            write_record(directory, assignment_id, RunRecord(state="failed", exit_code=1))
            raise

        record = read_record(directory, assignment_id) or RunRecord(state="starting")
        record.pid = pid
        record.pgid = pgid
        record.deadline_epoch = deadline
        write_record(directory, assignment_id, record)
        return record.to_result()

    def inspect(self, assignment_id: str) -> RunResult:
        """Return the current state of an assignment, reconciling liveness and deadline."""
        directory = self._dir()
        record = read_record(directory, assignment_id)
        if record is None:
            return RunResult(state="unknown")
        if record.state in TERMINAL_STATES:
            return record.to_result()

        if record.deadline_epoch is not None and self._clock() >= record.deadline_epoch:
            self._killer(record.pgid)
            record.state = "timed_out"
            record.exit_code = 124
            write_record(directory, assignment_id, record)
            return record.to_result()

        if record.pid is not None and not self._is_alive(record.pid):
            # Re-read once in case the runner wrote its terminal state right before exiting.
            refreshed = read_record(directory, assignment_id)
            if refreshed is not None and refreshed.state in TERMINAL_STATES:
                return refreshed.to_result()
            record.state = "failed"
            record.exit_code = 1
            write_record(directory, assignment_id, record)

        return record.to_result()

    def cancel(self, assignment_id: str) -> RunResult:
        """Cancel a running assignment by terminating its process group."""
        directory = self._dir()
        record = read_record(directory, assignment_id)
        if record is None:
            return RunResult(state="unknown")
        if record.state in TERMINAL_STATES:
            return record.to_result()

        self._killer(record.pgid)
        record.state = "cancelled"
        record.exit_code = -15
        write_record(directory, assignment_id, record)
        return record.to_result()


MCP = MCPServer("agentcy-antigravity")
_SERVICE = PluginService()


@MCP.tool()
def capabilities() -> Capabilities:
    """Declare supported fresh-run contract version and caps."""
    return _SERVICE.capabilities()


@MCP.tool()
def start(
    assignment_id: AssignmentId,
    workspace: str,
    bridge_home: str,
    join_code: str,
    model: str,
    timeout_seconds: Timeout,
    token_cap: TokenCap | None = None,
    cost_cap_microusd: CostCap | None = None,
) -> RunResult:
    """Start one detached read-only Antigravity worker for an assignment."""
    return _SERVICE.start(
        assignment_id=assignment_id,
        workspace=workspace,
        bridge_home=bridge_home,
        join_code=join_code,
        model=model,
        timeout_seconds=timeout_seconds,
        token_cap=token_cap,
        cost_cap_microusd=cost_cap_microusd,
    )


@MCP.tool()
def inspect(assignment_id: AssignmentId) -> RunResult:
    """Inspect an assignment without starting a new process."""
    return _SERVICE.inspect(assignment_id)


@MCP.tool()
def cancel(assignment_id: AssignmentId) -> RunResult:
    """Cancel an active assignment and persist the cancelled state."""
    return _SERVICE.cancel(assignment_id)


def main() -> None:
    """Serve the fresh-run plugin over MCP stdio."""
    os.umask(0o077)
    MCP.run(transport="stdio")


if __name__ == "__main__":
    main()
