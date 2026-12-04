---
type: "Decision"
title: "Keep the retry limits"
description: "The current retry limits stay."
tags: ["retries", "worker"]
status: "stable"
generated: {"by": "lead/claude-opus-5-5", "at": "2025-12-05T14:00:40Z"}
verified:
  - {"by": "human:operator", "at": "2025-12-05T14:00:50Z"}
sources:
  - {"id": "m10", "resource": "/references/transcript.md#m10", "author": "reviewer/zai-glm-5", "last_modified": "2025-12-05T14:00:10Z"}
  - {"id": "retry-go", "resource": "repo:internal/worker/retry.go#L40-L58", "x-agentcy-excerpt": "if !job.Idempotent {", "x-agentcy-commit": "abc1234"}
x-agentcy-trust: "human-reviewed"
---

The limits are fine.[^m10] The check is in the retry loop.[^retry-go]

[^m10]: Finding from Reviewer

[^retry-go]: repo:internal/worker/retry.go\#L40-L58 at commit abc1234
