# Connect the VictoriaMetrics MCP server

The server is [mcp-victoriametrics](https://github.com/VictoriaMetrics/mcp-victoriametrics). The user runs these commands: they need the store's address and credentials. Give the commands, with placeholders, and stop.

With the binary from the project's Releases page:

```bash
claude mcp add victoriametrics \
  -e VM_INSTANCE_ENTRYPOINT=<URL of vmsingle or vmselect> \
  -e VM_INSTANCE_TYPE=<single|cluster> \
  -- /path/to/mcp-victoriametrics
```

With a server that already runs in HTTP mode:

```bash
claude mcp add victoriametrics --transport http http://<host>:8080/mcp
```

- `VM_INSTANCE_ENTRYPOINT` is the root URL, without `/api/v1` or `/select/<tenant>/prometheus`.
- `VM_INSTANCE_TYPE=cluster` adds the tenant path; `VM_DEFAULT_TENANT_ID` sets the tenant (default `0`). Behind a proxy that adds the tenant itself, use `single`.
- `VM_INSTANCE_BEARER_TOKEN` or `VM_INSTANCE_HEADERS` carry credentials. `claude mcp add` stores them in the Claude Code configuration, so keep the default `local` scope: `--scope project` writes `.mcp.json`, which is committed.
- One server reads one store. For several stores add one server each, with a name that says what it holds, such as `vm-kubernetes` and `vm-netapp`.

Check: `count(up)` through the `query` tool returns a number.
