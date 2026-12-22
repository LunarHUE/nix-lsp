#!/usr/bin/env python3
"""Run one short LSP session against a nixls command and fail if it breaks.

Usage: smoke-lsp.py COMMAND [ARG...]

The command can be a container, for example:
  smoke-lsp.py docker run --rm -i -v "$PWD/nixls:/nixls:ro" alpine /nixls
"""

import json
import subprocess
import sys
import threading

# Long enough for a slow container start. A server that hangs is killed.
TIMEOUT_SECONDS = 60


def main(command):
    server = subprocess.Popen(command, stdin=subprocess.PIPE, stdout=subprocess.PIPE)
    timer = threading.Timer(TIMEOUT_SECONDS, server.kill)
    timer.start()
    try:
        session(server)
    except (OSError, EOFError, ValueError) as err:
        server.kill()
        sys.exit(f"smoke test failed: {err or type(err).__name__} (exit code {server.wait()})")
    finally:
        timer.cancel()
    print("smoke test passed:", " ".join(command))


def session(server):
    # The datasets are off, so the server never uses the network.
    send(server, id=1, method="initialize", params={
        "processId": None,
        "rootUri": None,
        "capabilities": {},
        "initializationOptions": {"optionsPath": "off", "packagesPath": "off"},
    })
    check("capabilities" in reply(server, 1), "initialize returned no capabilities")
    send(server, method="initialized", params={})

    # The syntax error proves that the parser works.
    uri = "file:///smoke.nix"
    send(server, method="textDocument/didOpen", params={
        "textDocument": {"uri": uri, "languageId": "nix", "version": 1, "text": "{ a = ; }"},
    })
    while True:
        message = receive(server)
        if message.get("method") != "textDocument/publishDiagnostics":
            continue
        params = message["params"]
        if params["uri"] == uri and params["diagnostics"]:
            break

    send(server, id=2, method="shutdown")
    check(reply(server, 2) is None, "shutdown did not return null")
    send(server, method="exit")
    server.stdin.close()
    check(server.wait() == 0, "the server did not exit cleanly")


def send(server, **message):
    body = json.dumps({"jsonrpc": "2.0", **message}).encode()
    server.stdin.write(b"Content-Length: %d\r\n\r\n" % len(body) + body)
    server.stdin.flush()


def receive(server):
    length = None
    while (line := server.stdout.readline()) != b"\r\n":
        if not line:
            raise EOFError("the server closed its output")
        name, _, value = line.partition(b":")
        if name.lower() == b"content-length":
            length = int(value)
    if length is None:
        raise ValueError("a message has no Content-Length")
    return json.loads(server.stdout.read(length))


def reply(server, request_id):
    while True:
        message = receive(server)
        if "method" in message or message.get("id") != request_id:
            continue
        check("error" not in message, f"request {request_id} failed: {message.get('error')}")
        return message["result"]


def check(ok, problem):
    if not ok:
        raise ValueError(problem)


if __name__ == "__main__":
    if len(sys.argv) < 2:
        sys.exit(__doc__)
    main(sys.argv[1:])
