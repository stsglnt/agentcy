// Package protocol embeds the checked-in protocol files that the Go code serves verbatim.
package protocol

import _ "embed"

// The recorded tools/list results of the Python shim and fresh worker. The Go shim
// uses them as the baseline for tool names, descriptions and schemas. The
// Python MCP SDK writes the members of each input schema in a different order in the two
// protocol eras, so each era has its own file: the 2026-07-28 era in *.golden.json and the
// 2025-11-25 handshake era in *.legacy.golden.json. The shim's files are copies of
// mcp-transcripts/tools-list.<era>.json; the fresh worker's were captured from
// the former Python fresh worker the same way.
var (
	//go:embed mcp-tools.golden.json
	MCPTools []byte

	//go:embed mcp-tools.legacy.golden.json
	MCPToolsLegacy []byte

	//go:embed mcp-tools.fresh-worker.golden.json
	FreshWorkerTools []byte

	//go:embed mcp-tools.fresh-worker.legacy.golden.json
	FreshWorkerToolsLegacy []byte
)

// The updates to the recorded tool lists, the same in both eras: the knowledge-base and
// pool-task tools, and new optional arguments of recorded tools. "descriptions" replaces
// recorded tool descriptions. "addedProperties" appends input schema properties to
// recorded tools. "tools" appends tools to the list.
var (
	//go:embed mcp-tools.additions.golden.json
	MCPToolsAdditions []byte

	//go:embed mcp-tools.fresh-worker.additions.golden.json
	FreshWorkerToolsAdditions []byte
)
