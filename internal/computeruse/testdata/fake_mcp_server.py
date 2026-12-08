#!/usr/bin/env python3
# Minimal MCP-ish stdio server for the proxy test: newline-delimited JSON-RPC.
# Answers initialize with a result, echoes tools/call so a forwarded call is
# observable, and ignores notifications. Not a full MCP implementation.
import sys
import json


def main():
    for line in sys.stdin:
        line = line.strip()
        if not line:
            continue
        try:
            msg = json.loads(line)
        except Exception:
            continue
        method = msg.get("method")
        mid = msg.get("id")
        if method == "initialize":
            out = {
                "jsonrpc": "2.0",
                "id": mid,
                "result": {
                    "protocolVersion": "2025-06-18",
                    "capabilities": {"tools": {}},
                    "serverInfo": {"name": "fake", "version": "1"},
                },
            }
        elif method == "tools/call":
            params = msg.get("params") or {}
            name = params.get("name", "")
            args = params.get("arguments") or {}
            out = {
                "jsonrpc": "2.0",
                "id": mid,
                "result": {
                    "content": [
                        {"type": "text", "text": "CALLED %s url=%s" % (name, args.get("url", ""))}
                    ],
                    "isError": False,
                },
            }
        elif mid is not None:
            out = {"jsonrpc": "2.0", "id": mid, "result": {}}
        else:
            # a notification: nothing to answer
            continue
        sys.stdout.write(json.dumps(out) + "\n")
        sys.stdout.flush()


if __name__ == "__main__":
    main()
