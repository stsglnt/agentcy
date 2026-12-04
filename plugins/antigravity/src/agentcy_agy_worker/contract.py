"""Version 1 of the agentcy fresh-run MCP contract (protocol/fresh-runs.v1.schema.json)."""

from typing import Annotated, Literal

from pydantic import BaseModel, ConfigDict, Field, StringConstraints

AssignmentId = Annotated[str, StringConstraints(pattern=r"^[a-f0-9]{32}$")]
RunState = Literal["starting", "running", "finished", "failed", "cancelled", "timed_out", "unknown"]
Timeout = Annotated[int, Field(ge=1, le=3600)]
TokenCap = Annotated[int, Field(gt=0, le=100_000_000)]
CostCap = Annotated[int, Field(gt=0, le=100_000_000)]
TokenUsage = Annotated[int, Field(ge=0, le=1_000_000_000)]

TERMINAL_STATES: frozenset[str] = frozenset({"finished", "failed", "cancelled", "timed_out"})
MAX_TOKEN_USAGE = 1_000_000_000


class ContractModel(BaseModel):
    """Validate cross-process messages without echoing input values in errors."""

    model_config = ConfigDict(extra="forbid", hide_input_in_errors=True)


class Capabilities(ContractModel):
    """Declare the contract version and optional hard limits enforced by this plugin."""

    version: Literal[1] = 1
    token_cap: bool = False
    cost_cap: bool = False


class RunResult(ContractModel):
    """Report provider run state without returning native identifiers or message content."""

    state: RunState
    exit_code: int | None = None
    input_tokens: TokenUsage | None = None
    output_tokens: TokenUsage | None = None
    cache_read_tokens: TokenUsage | None = None
    cache_creation_tokens: TokenUsage | None = None


def clamp_tokens(value: int | None) -> int | None:
    """Clamp an optional token counter into the contract range."""
    if value is None:
        return None
    return max(0, min(int(value), MAX_TOKEN_USAGE))
