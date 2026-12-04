"""Private per-assignment state persistence and process-group lifecycle helpers."""

import errno
import json
import os
import re
import signal
import tempfile
import time
from dataclasses import asdict, dataclass
from pathlib import Path

from agentcy_agy_worker.contract import RunResult, RunState, clamp_tokens

_ASSIGNMENT_ID_RE = re.compile(r"^[a-f0-9]{32}$")
_STATE_SUBDIR = "antigravity-runs"


@dataclass
class RunRecord:
    """Persisted metadata for one fresh-run assignment. Holds no secrets or chat content."""

    state: RunState
    pid: int | None = None
    pgid: int | None = None
    deadline_epoch: float | None = None
    exit_code: int | None = None
    input_tokens: int | None = None
    output_tokens: int | None = None
    cache_read_tokens: int | None = None
    cache_creation_tokens: int | None = None

    def to_result(self) -> RunResult:
        """Convert this record into the public fresh-runs v1 RunResult."""
        return RunResult(
            state=self.state,
            exit_code=self.exit_code,
            input_tokens=clamp_tokens(self.input_tokens),
            output_tokens=clamp_tokens(self.output_tokens),
            cache_read_tokens=clamp_tokens(self.cache_read_tokens),
            cache_creation_tokens=clamp_tokens(self.cache_creation_tokens),
        )


def resolve_state_dir(override: Path | None = None) -> Path:
    """Return and validate the owner-only (0700) state directory."""
    if override is not None:
        base = override
    elif env_dir := os.getenv("AGENTCY_AGY_STATE_DIR"):
        base = Path(env_dir)
    else:
        bridge_home = Path(os.getenv("AGENTCY_HOME", str(Path.home() / ".agentcy")))
        base = bridge_home / _STATE_SUBDIR

    base.mkdir(mode=0o700, parents=True, exist_ok=True)
    if base.is_symlink():
        raise ValueError("Plugin state directory must not be a symlink")
    stat_info = base.stat()
    if stat_info.st_uid != os.getuid() or stat_info.st_mode & 0o077:
        raise ValueError("Plugin state directory must be owned by you with mode 0700")
    return base.resolve()


def record_path(directory: Path, assignment_id: str) -> Path:
    """Return the validated state file path for one assignment ID."""
    if not _ASSIGNMENT_ID_RE.match(assignment_id):
        raise ValueError("Invalid assignment ID")
    return directory / f"{assignment_id}.json"


def read_record(directory: Path, assignment_id: str) -> RunRecord | None:
    """Read an assignment record, or return None if no record exists."""
    path = record_path(directory, assignment_id)
    if path.is_symlink() or not path.is_file():
        return None
    raw = json.loads(path.read_text(encoding="utf-8"))
    return RunRecord(
        state=raw["state"],
        pid=raw.get("pid"),
        pgid=raw.get("pgid"),
        deadline_epoch=raw.get("deadline_epoch"),
        exit_code=raw.get("exit_code"),
        input_tokens=raw.get("input_tokens"),
        output_tokens=raw.get("output_tokens"),
        cache_read_tokens=raw.get("cache_read_tokens"),
        cache_creation_tokens=raw.get("cache_creation_tokens"),
    )


def write_record(directory: Path, assignment_id: str, record: RunRecord) -> None:
    """Atomically write an assignment record with owner-only (0600) permissions."""
    target = record_path(directory, assignment_id)
    payload = json.dumps(asdict(record), sort_keys=True).encode("utf-8")
    fd, tmp_name = tempfile.mkstemp(prefix=f".{assignment_id}.", dir=directory)
    tmp_path = Path(tmp_name)
    try:
        os.fchmod(fd, 0o600)
        with os.fdopen(fd, "wb") as handle:
            handle.write(payload)
        os.replace(tmp_path, target)
    except OSError:
        tmp_path.unlink(missing_ok=True)
        raise


def process_alive(pid: int | None) -> bool:
    """Return True if a process with the given PID still exists."""
    if pid is None or pid <= 0:
        return False
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        return True
    return True


def terminate_group(pgid: int | None, grace_seconds: float = 1.5) -> None:
    """Send SIGTERM to a process group, escalating to SIGKILL after grace_seconds."""
    if pgid is None or pgid <= 0:
        return
    if not _signal_group(pgid, signal.SIGTERM):
        return
    deadline = time.monotonic() + grace_seconds
    while time.monotonic() < deadline:
        if not process_alive(pgid):
            return
        time.sleep(0.05)
    _signal_group(pgid, signal.SIGKILL)


def _signal_group(pgid: int, sig: int) -> bool:
    """Send sig to process group -pgid; return False if the group no longer exists."""
    try:
        os.killpg(pgid, sig)
    except OSError as exc:
        if exc.errno in (errno.ESRCH, errno.EPERM):
            return False
        raise
    return True
