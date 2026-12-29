# 01 · Go backend and native SwiftUI clients

**Accepted.** Use Go for the Linux services, pgx for PostgreSQL transactions and SwiftUI for macOS and iOS. The [Go module](../../go.mod) pins application dependencies. The [Dockerfile](../../Dockerfile) builds the service binary and packages the model CLI in the agent image. The offline supplier replay uses its own binaries.

The worker owns scheduling and transaction boundaries. NATS carries work and results between roles. Keep inference separate from the database login and private content mount.

Node, pnpm and TypeScript support [protocol checks](../../contracts/README.md). The web client is a static app in [its own container](22-web-container.md). Running Waddleby does not require a Node server.
