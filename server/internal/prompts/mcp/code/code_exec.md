Run a bounded JavaScript program that calls the session's read-only Persona tools concurrently and keeps the large results inside the sandbox for filtering, joining, deduplication and aggregation. Use it for deterministic multi-source queries, batch reads and payloads too large to inspect whole; the script returns only the small aggregated answer.

The sandbox exposes `args` (the JSON `args` object), `tools.<name>(arguments)` for one read-only tool call, and `tools.parallel(tasks)` / `tools.batch(tasks)` where each task is `{name, args}` (up to 6 concurrent, at most 32 calls). `tools.list()` returns the callable read-only tool names. The runtime enforces a 25s default timeout (max 60s), 32 tool calls, an 8 KiB result cap and a 64 KiB code cap; intermediate results stay in the VM and are not written to the conversation.

Selection rule: prefer `code_exec` for 3 or more same-shape read-only queries, cross-source checks, multi-keyword searches, cross-project or cross-conversation counts, and large payloads that need filter/dedupe/statistics before reading. Use an ordinary tool directly for 1-2 small point lookups. Only tools tagged `access: "read"` are callable; write tools (create, update, delete, send, move, run, approve) are never executed here and must be called through the normal tool chain so their approval cards and audit apply. P1 is read-only aggregation; single-write passthrough is a later, separately approved boundary.

Example:
```js
const todos = await tools.parallel([
  { name: "todo_list", args: { status: "open" } },
  { name: "inbox_list", args: {} },
]);
const items = [...(todos[0]?.data?.todos ?? []), ...(todos[1]?.data?.messages ?? [])];
const byProject = {};
for (const it of items) { const p = it.project || "unknown"; byProject[p] = (byProject[p] || 0) + 1; }
return { total: items.length, byProject };
```
{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["code"],
  "properties": {
    "code": {
      "type": "string",
      "description": "Bounded JavaScript source (up to 64 KiB). Use await tools.<name>(args) or await tools.parallel([{name,args}]) for read-only calls; return a JSON-serializable value as the result."
    },
    "args": {
      "type": "object",
      "description": "Optional JSON object exposed to the script as the frozen global `args`.",
      "additionalProperties": true
    }
  }
}
```
