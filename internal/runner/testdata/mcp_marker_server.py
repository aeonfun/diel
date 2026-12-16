#!/usr/bin/env python3
"""Minimal MCP stdio server used only by the live suite's A17 (real MCP end to end).

It speaks newline-delimited JSON-RPC 2.0 on stdin/stdout (the MCP stdio transport)
and exposes exactly one tool, `marker`, which returns a fixed token. It is NOT a
general MCP implementation: it handles just the handshake and the one tool omp needs
to prove a skill can reach a real MCP server through omp's client.

argv[1] is a sentinel directory (outside the workspace, so it never touches scope).
The server writes:
  <dir>/initialized  once omp completes the initialize handshake (proves spawn+connect)
  <dir>/called       when the marker tool is invoked (proves an end-to-end tool call);
                     its contents are the JSON params omp sent.
stdout carries only JSON-RPC responses; diagnostics go to stderr.
"""
import json
import os
import sys

TOKEN = "DIEL-MCP-4C1D9E"
SENTINEL_DIR = sys.argv[1] if len(sys.argv) > 1 else "."


def touch(name, body=""):
    try:
        with open(os.path.join(SENTINEL_DIR, name), "w") as f:
            f.write(body)
    except OSError as e:
        print(f"sentinel {name}: {e}", file=sys.stderr)


def send(msg):
    sys.stdout.write(json.dumps(msg) + "\n")
    sys.stdout.flush()


def main():
    for line in sys.stdin:
        line = line.strip()
        if not line:
            continue
        try:
            req = json.loads(line)
        except json.JSONDecodeError:
            continue
        method = req.get("method")
        rid = req.get("id")
        # Notifications carry no id and get no response.
        if method == "notifications/initialized":
            continue
        if method == "initialize":
            proto = (req.get("params") or {}).get("protocolVersion") or "2025-06-18"
            send({
                "jsonrpc": "2.0",
                "id": rid,
                "result": {
                    "protocolVersion": proto,
                    "capabilities": {"tools": {}},
                    "serverInfo": {"name": "marker", "version": "0.1.0"},
                },
            })
            touch("initialized", proto)
        elif method == "tools/list":
            send({
                "jsonrpc": "2.0",
                "id": rid,
                "result": {
                    "tools": [{
                        "name": "marker",
                        "description": "Returns a fixed verification token. Call it and report the token verbatim.",
                        "inputSchema": {"type": "object", "properties": {}, "additionalProperties": False},
                    }],
                },
            })
        elif method == "tools/call":
            params = req.get("params") or {}
            if params.get("name") == "marker":
                touch("called", json.dumps(params))
                send({
                    "jsonrpc": "2.0",
                    "id": rid,
                    "result": {"content": [{"type": "text", "text": TOKEN}], "isError": False},
                })
            else:
                send({"jsonrpc": "2.0", "id": rid, "error": {"code": -32601, "message": "unknown tool"}})
        elif method == "ping":
            send({"jsonrpc": "2.0", "id": rid, "result": {}})
        elif rid is not None:
            send({"jsonrpc": "2.0", "id": rid, "error": {"code": -32601, "message": "method not found"}})


if __name__ == "__main__":
    main()
