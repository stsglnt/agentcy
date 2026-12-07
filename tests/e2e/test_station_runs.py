"""Exercise `agentcy run` against a real core with a fixed station of 16 cores.

With `total_cores` 16 the budget is 12 cores and a run without `--cores` asks for 6, so
two held runs fill the budget and a third waits.
"""

import asyncio
import json
import os
import signal
import socket
import subprocess
import time
from collections.abc import Callable, Iterator
from pathlib import Path
from tempfile import TemporaryDirectory
from typing import Any

import pytest
from entry_points import shim_command

# pytest registers the imported bridge_home fixture for this module.
from test_stdio_conversation import (
    bridge_home,  # noqa: F401
    call,
    connect,
)

TIMEOUT = 10
# The RAM gate and the load and memory alerts are off, so the load and the free memory of
# the test machine cannot hold a run or raise the pressure.
STATION_CONFIG = {
    "total_cores": 16,
    "memory_min_available_percent": 0,
    "memory_alert_percent": 0,
    "load_alert_percent": 0,
}
WAITING_LINE = "agentcy run: waiting for 6 cores, position 1, 12 of 12 in use (reason: cores)"
WAIT_TIMEOUT_EXIT = 75
HOLD_SECONDS = "30"


@pytest.fixture
def station_home(bridge_home: Path) -> Path:  # noqa: F811
    """Give the test core a private station.json with a budget of 12 cores."""
    config = bridge_home / "station.json"
    config.write_text(json.dumps(STATION_CONFIG))
    config.chmod(0o600)
    return bridge_home


@pytest.fixture
def held_runs() -> Iterator[list[subprocess.Popen[str]]]:
    """Collect wrapper processes and kill their process groups when the test ends."""
    processes: list[subprocess.Popen[str]] = []
    yield processes
    for process in processes:
        # Each wrapper leads its own process group, so this also reaches a command that
        # outlived its killed wrapper.
        try:
            os.killpg(process.pid, signal.SIGKILL)
        except (ProcessLookupError, PermissionError):
            # macOS returns EPERM instead of ESRCH when the group leader already exited
            # and is a zombie, so a finished group counts as gone here too.
            pass
        process.wait(timeout=TIMEOUT)


def wrapper_environment(home: Path, **extra: str) -> dict[str, str]:
    """Return a minimal environment that points the wrapper at the test core."""
    return {"AGENTCY_HOME": str(home), "PATH": os.defpath, **extra}


def run_wrapped(
    home: Path, arguments: list[str], environment: dict[str, str] | None = None
) -> subprocess.CompletedProcess[str]:
    """Run `agentcy run` with arguments to completion and capture its output."""
    # The test runs the configured shim with an argument list and no shell.
    # nosemgrep: dangerous-subprocess-use-audit
    return subprocess.run(  # noqa: S603
        [shim_command(), "run", *arguments],
        env=environment or wrapper_environment(home),
        stdin=subprocess.DEVNULL,
        capture_output=True,
        text=True,
        timeout=TIMEOUT,
        check=False,
    )


def start_wrapped(
    home: Path, held: list[subprocess.Popen[str]], arguments: list[str]
) -> subprocess.Popen[str]:
    """Start `agentcy run` in its own process group and register it for cleanup."""
    # The test runs the configured shim with an argument list and no shell.
    # nosemgrep: dangerous-subprocess-use-audit
    process = subprocess.Popen(  # noqa: S603
        [shim_command(), "run", *arguments],
        env=wrapper_environment(home),
        stdin=subprocess.DEVNULL,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        start_new_session=True,
    )
    held.append(process)
    return process


def station_snapshot(home: Path) -> dict[str, Any]:
    """Read the station snapshot from the core with operator_station."""
    key = (home / "operator.key").read_text()
    request = {"version": 1, "key": key, "action": "operator_station"}
    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as connection:
        connection.settimeout(TIMEOUT)
        connection.connect(str(home / "core.sock"))
        connection.sendall(json.dumps(request).encode() + b"\n")
        with connection.makefile("r") as reader:
            reply = json.loads(reader.readline())
    assert "result" in reply, reply
    return reply["result"]


def wait_for_station(home: Path, condition: Callable[[dict[str, Any]], bool]) -> dict[str, Any]:
    """Poll the station snapshot until condition holds, or fail after TIMEOUT seconds."""
    deadline = time.monotonic() + TIMEOUT
    snapshot = station_snapshot(home)
    while not condition(snapshot):
        if time.monotonic() >= deadline:
            pytest.fail(f"The station never reached the expected state: {snapshot}")
        time.sleep(0.05)
        snapshot = station_snapshot(home)
    return snapshot


def fill_budget(home: Path, held: list[subprocess.Popen[str]]) -> list[subprocess.Popen[str]]:
    """Start two long default runs and wait until they hold all 12 cores."""
    holders = [
        start_wrapped(home, held, ["--label", f"holder-{index}", "--", "sleep", HOLD_SECONDS])
        for index in range(2)
    ]
    wait_for_station(home, lambda snapshot: snapshot["granted"] == 12)
    return holders


def test_run_returns_the_exit_code_of_the_command(station_home: Path) -> None:
    """The wrapper exits with the code of the command it ran."""
    finished = run_wrapped(station_home, ["--", "sh", "-c", "exit 3"])
    assert finished.returncode == 3, finished.stderr


def test_run_caps_the_parallelism_of_the_command(station_home: Path) -> None:
    """The command sees the granted cores in its environment and in `{cores}`."""
    environment = wrapper_environment(station_home, GOMAXPROCS="64")
    script = 'echo "$AGENTCY_CORES $GOMAXPROCS $1"'
    finished = run_wrapped(
        station_home, ["--", "sh", "-c", script, "sh", "--jobs={cores}"], environment
    )
    assert finished.returncode == 0, finished.stderr
    assert finished.stdout == "6 6 --jobs=6\n"


def test_run_stops_waiting_after_the_wait_timeout(
    station_home: Path, held_runs: list[subprocess.Popen[str]]
) -> None:
    """A run that cannot get cores in time prints the waiting line and exits with 75."""
    fill_budget(station_home, held_runs)
    finished = run_wrapped(station_home, ["--wait-timeout", "1s", "--", "sh", "-c", "exit 0"])
    assert finished.returncode == WAIT_TIMEOUT_EXIT, finished.stderr
    assert WAITING_LINE in finished.stderr
    assert "stopped waiting after 1s" in finished.stderr


def test_killed_wrapper_frees_its_grant(
    station_home: Path, held_runs: list[subprocess.Popen[str]]
) -> None:
    """SIGKILL of a wrapper that holds cores lets the next waiting run start."""
    holders = fill_budget(station_home, held_runs)
    waiting = start_wrapped(station_home, held_runs, ["--", "sh", "-c", "echo started"])
    wait_for_station(station_home, lambda snapshot: snapshot["queued"] == 1)
    os.kill(holders[0].pid, signal.SIGKILL)
    stdout, stderr = waiting.communicate(timeout=TIMEOUT)
    assert waiting.returncode == 0, stderr
    assert stdout == "started\n"
    assert WAITING_LINE in stderr


def test_run_fails_open_without_a_core() -> None:
    """With no core and no way to start one, the run goes on with a quarter of the CPUs."""
    with TemporaryDirectory(prefix="agentcy-e2e-", dir="/tmp") as directory:
        home = Path(directory)
        # A core binary that does not exist makes the wrapper's core start fail at once.
        environment = wrapper_environment(home, AGENTCY_CORE_BIN=str(home / "missing-core"))
        finished = run_wrapped(home, ["--", "sh", "-c", 'echo "$AGENTCY_CORES"'], environment)
    fallback = max(1, (os.cpu_count() or 1) // 4)
    assert finished.returncode == 0, finished.stderr
    assert finished.stdout == f"{fallback}\n"
    cores = "1 core" if fallback == 1 else f"{fallback} cores"
    assert f"agentcy run: station not reachable, running with {cores}\n" in finished.stderr


def test_lead_read_shows_the_station_queue(
    station_home: Path, held_runs: list[subprocess.Popen[str]]
) -> None:
    """A lead's waiting read carries the compact station with the runs and the queue."""
    workspace = station_home / "workspace"
    workspace.mkdir()
    fill_budget(station_home, held_runs)
    start_wrapped(station_home, held_runs, ["--label", "pytest", "--", "true"])
    wait_for_station(station_home, lambda snapshot: snapshot["queued"] == 1)

    async def read_as_lead() -> dict[str, Any]:
        async with connect(station_home, workspace) as lead:
            created = await call(
                lead, "create_conversation", brief="Station", your_name="Lead", invitees=["Worker"]
            )
            return await call(lead, "read_messages", token=created["token"], wait_seconds=1)

    page = asyncio.run(read_as_lead())
    station = page["station"]
    assert station["budget"] == 12
    assert station["granted"] == 12
    assert station["queued"] == 1
    # The two holders start at the same time, so either can get its grant first.
    assert sorted(run["label"] for run in station["runs"]) == ["holder-0", "holder-1"]
    assert [(run["label"], run["cores"]) for run in station["queue"]] == [("pytest", 6)]
    assert "folder" not in station["queue"][0]
    # The operating system can still report critical memory, and the note then names the
    # pressure and the waiting run in other words.
    assert "1 heavy run waits" in page["next"] or "1 run waits" in page["next"]


def test_stdio_results_carry_a_working_run_command(station_home: Path) -> None:
    """Create and join results over stdio give the same run_command, and it runs."""
    workspace = station_home / "workspace"
    workspace.mkdir()

    async def create_and_join() -> tuple[str, str]:
        async with (
            connect(station_home, workspace) as lead,
            connect(station_home, workspace) as worker,
        ):
            created = await call(
                lead, "create_conversation", brief="Station", your_name="Lead", invitees=["Worker"]
            )
            joined = await call(worker, "join_conversation", code=created["invitations"]["Worker"])
            return created["run_command"], joined["run_command"]

    created_command, joined_command = asyncio.run(create_and_join())
    assert created_command == joined_command == f"{shim_command()} run --"
    # The test runs the wrapper command the bridge gave, as a worker's shell would.
    # nosemgrep: dangerous-subprocess-use-audit
    finished = subprocess.run(  # noqa: S603
        ["/bin/sh", "-c", f"{joined_command} true"],
        env=wrapper_environment(station_home),
        stdin=subprocess.DEVNULL,
        capture_output=True,
        text=True,
        timeout=TIMEOUT,
        check=False,
    )
    assert finished.returncode == 0, finished.stderr
