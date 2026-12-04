"""Unit and contract tests for the Antigravity fresh-run worker plugin."""

from pathlib import Path
from types import SimpleNamespace

import pytest

from agentcy_agy_worker.runner import extract_usage
from agentcy_agy_worker.server import PluginService
from agentcy_agy_worker.state import RunRecord, record_path, resolve_state_dir, write_record

VALID_ID = "a" * 32
OTHER_ID = "b" * 32
TEST_JOIN_CODE = "test-join-code-do-not-persist"


def _make_service(
    tmp_path: Path,
    *,
    launches: list[dict[str, object]] | None = None,
    killed: list[int | None] | None = None,
    alive: bool = True,
    now: list[float] | None = None,
) -> tuple[PluginService, Path, Path, Path]:
    tmp_path.mkdir(parents=True, exist_ok=True)
    state_dir = tmp_path / "state"
    state_dir.mkdir(mode=0o700)
    workspace = tmp_path / "workspace"
    workspace.mkdir()
    bridge_home = tmp_path / "bridge"
    bridge_home.mkdir(mode=0o700)
    fake_bin = tmp_path / "agentcy"
    fake_bin.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
    fake_bin.chmod(0o700)

    launch_log = launches if launches is not None else []
    kill_log = killed if killed is not None else []
    clock_box = now if now is not None else [1000.0]

    def fake_launcher(_dir: Path, _aid: str, payload: dict[str, object]) -> tuple[int, int]:
        launch_log.append(payload)
        return (4242, 4242)

    service = PluginService(
        state_dir=state_dir,
        launcher=fake_launcher,
        clock=lambda: clock_box[0],
        is_alive=lambda _pid: alive,
        killer=kill_log.append,
        agentcy_bin_resolver=lambda: str(fake_bin),
    )
    return service, state_dir, workspace, bridge_home


def test_capabilities_declares_v1(tmp_path: Path) -> None:
    service, *_ = _make_service(tmp_path)
    caps = service.capabilities()
    assert caps.version == 1
    assert caps.token_cap is False
    assert caps.cost_cap is False


def test_start_idempotent_and_never_persists_join_code(tmp_path: Path) -> None:
    launches: list[dict[str, object]] = []
    service, state_dir, workspace, bridge_home = _make_service(tmp_path, launches=launches)

    first = service.start(
        assignment_id=VALID_ID,
        workspace=str(workspace),
        bridge_home=str(bridge_home),
        join_code=TEST_JOIN_CODE,
        model="gemini-2.5-flash",
        timeout_seconds=120,
    )
    assert first.state == "starting"
    assert len(launches) == 1
    assert launches[0]["join_code"] == TEST_JOIN_CODE

    # Calling start again with the same assignment ID must not spawn a second process.
    second = service.start(
        assignment_id=VALID_ID,
        workspace=str(workspace),
        bridge_home=str(bridge_home),
        join_code=TEST_JOIN_CODE,
        model="gemini-2.5-flash",
        timeout_seconds=120,
    )
    assert second.state == "starting"
    assert len(launches) == 1

    # State file must be 0600 and never contain the join code.
    path = record_path(state_dir, VALID_ID)
    assert path.stat().st_mode & 0o077 == 0
    assert TEST_JOIN_CODE not in path.read_text(encoding="utf-8")


def test_inspect_unknown_alive_dead_and_timeout(tmp_path: Path) -> None:
    killed: list[int | None] = []
    now = [1000.0]
    service, _state_dir, workspace, bridge_home = _make_service(
        tmp_path, killed=killed, alive=True, now=now
    )
    assert service.inspect(OTHER_ID).state == "unknown"

    service.start(
        assignment_id=VALID_ID,
        workspace=str(workspace),
        bridge_home=str(bridge_home),
        join_code=TEST_JOIN_CODE,
        model="gemini-2.5-flash",
        timeout_seconds=60,
    )
    assert service.inspect(VALID_ID).state == "starting"

    # Advance past deadline -> killer invoked and state becomes timed_out.
    now[0] = 1061.0
    timed_out = service.inspect(VALID_ID)
    assert timed_out.state == "timed_out"
    assert timed_out.exit_code == 124
    assert killed == [4242]

    # Dead PID without terminal state reconciles to failed.
    dead_service, dead_dir, _, _ = _make_service(tmp_path / "dead", alive=False)
    write_record(dead_dir, VALID_ID, RunRecord(state="running", pid=9999, pgid=9999))
    reconciled = dead_service.inspect(VALID_ID)
    assert reconciled.state == "failed"
    assert reconciled.exit_code == 1


def test_cancel_terminates_active_and_preserves_terminal(tmp_path: Path) -> None:
    killed: list[int | None] = []
    service, state_dir, workspace, bridge_home = _make_service(tmp_path, killed=killed)

    assert service.cancel(OTHER_ID).state == "unknown"

    service.start(
        assignment_id=VALID_ID,
        workspace=str(workspace),
        bridge_home=str(bridge_home),
        join_code=TEST_JOIN_CODE,
        model="gemini-2.5-flash",
        timeout_seconds=60,
    )
    cancelled = service.cancel(VALID_ID)
    assert cancelled.state == "cancelled"
    assert killed == [4242]

    # Cancelling again is a no-op and does not signal again.
    again = service.cancel(VALID_ID)
    assert again.state == "cancelled"
    assert killed == [4242]

    # Terminal finished record with token usage is preserved.
    write_record(
        state_dir,
        OTHER_ID,
        RunRecord(state="finished", exit_code=0, input_tokens=120, output_tokens=45),
    )
    finished = service.cancel(OTHER_ID)
    assert finished.state == "finished"
    assert finished.input_tokens == 120
    assert finished.output_tokens == 45


def test_extract_usage_subtracts_cached_and_clamps() -> None:
    response = SimpleNamespace(
        usage_metadata=SimpleNamespace(
            prompt_token_count=500,
            cached_content_token_count=200,
            candidates_token_count=75,
        )
    )
    usage = extract_usage(response)
    assert usage.input_tokens == 300
    assert usage.cache_read_tokens == 200
    assert usage.output_tokens == 75


def test_security_validations_reject_unsafe_inputs(tmp_path: Path) -> None:
    service, state_dir, _workspace, bridge_home = _make_service(tmp_path)

    with pytest.raises(ValueError, match="Invalid assignment ID"):
        record_path(state_dir, "../escape")

    with pytest.raises(ValueError, match="workspace"):
        service.start(
            assignment_id=VALID_ID,
            workspace="relative/workspace",
            bridge_home=str(bridge_home),
            join_code=TEST_JOIN_CODE,
            model="gemini-2.5-flash",
            timeout_seconds=60,
        )

    insecure_dir = tmp_path / "world-readable"
    insecure_dir.mkdir(mode=0o755)
    with pytest.raises(ValueError, match="mode 0700"):
        resolve_state_dir(insecure_dir)

    symlink_dir = tmp_path / "symlink-state"
    symlink_dir.symlink_to(state_dir)
    with pytest.raises(ValueError, match="symlink"):
        resolve_state_dir(symlink_dir)
