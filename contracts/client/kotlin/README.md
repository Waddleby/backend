# Waddleby JVM reference client

This is a protocol consumer and disposable conformance exercise, with no Go or Swift dependency. It needs a JDK 21 or later, curl and a SHA-256 tool. From this directory run `sh compile.sh`. It verifies the pinned compiler and JSON artifacts before executing them.

To run the integration check, use a **disposable** backend checkout. From its root run `WADDLEBY_KOTLIN_TEST=1 sh deploy/chat-test.sh` after compiling. The check creates synthetic messages and tasks. Never point it at an owner installation. The runner takes its token from the test secret file. It accepts loopback HTTP for this one test. The library also accepts HTTPS.

The exerciser pages over HTTP, upgrades to WebSocket, retries the same command on a different transport, reconnects, verifies a quoted message and snoozes and restores a task. It refuses every external approval. See [the v1 contract](../v1/README.md) for the wire definitions.

The consumer uses serialized calls and explicit sync. It intentionally has no UI, background notification listener, secure key store, durable production outbox or external action execution. A shipping client should persist the command and pairing before sending and refresh on connection changes.
