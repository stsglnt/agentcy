// Package memory implements the two-tier cross-repository knowledge base for agentcy.
//
// Tier 1 ("live_verified") stores structured findings, cross-repo contracts, and
// decisions in knowledge.sqlite3 after deterministic sub-millisecond verification of
// cited file line ranges against disk. Tier 1 claims are immediately searchable across
// federated repositories in the same project group via FTS5, with lazy staleness
// detection whenever cited files change on disk.
//
// Tier 2 ("published") promotes human-approved claims into enrolled Markdown files
// under the managed "## Verified claims" heading using crash-safe journaling and atomic
// temp-file renames while preserving human-written Markdown byte-for-byte.
package memory
