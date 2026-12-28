# Waddleby backend

## Choose the smallest owner for the behavior

- Start with an example and its counterexample. If reasonable people could disagree about an input's meaning, try the relevant [skill](inference/skills/) or [role prompt](inference/prompts/) first. Keep domain examples close to the procedure. Avoid growing English keyword lists or a parser for every document type.
- Give each skill one outcome, a narrow trigger and a clear stopping point. Use short steps. Keep examples and tool descriptions in one place. Pair a trigger with a similar request that should skip it.
- Give the model a small, scoped observation and an explicit action it can propose. Extend an existing tool or record before adding a new one. A skill can guide a choice. It has no power to grant access, authorize a write, schedule work or bypass a validator.
- Keep exact calculations, time zones, eligibility, access, evidence checks, versions, idempotency, delivery and transactions in Go. Every connector create, update or delete still needs explicit owner approval of the exact action. Recheck it at execution. Never blindly retry an unknown outcome.
- The private content volume owns file bytes. PostgreSQL owns revision selection and transactional state. Back up and restore the pair together. NATS carries work, steering and updates. Preserve one active turn per conversation, ordered corrections, separate worker scopes, and WebSocket first with HTTP fallback. Do not send private context to public research.

## Keep changes readable

Use the Go version in `go.mod`. Prefer a direct function in the domain package, named inputs and standard library facilities. Extract a boundary only when a caller needs it. Keep service wiring in `cmd` with fresh Cobra commands and typed Viper configuration. Give each goroutine a caller that stops and joins it. Keep historical migration bytes unchanged and update the checksum manifest for an added migration.

## Verification

- Identify the failure a check should catch. Prove the change locally. Proof is not a permanent test. Commit a test only if it catches a realistic regression that types, lint and existing tests miss, and we would drop work to fix that regression or it guards consent, privacy, storage, recovery, money or a wire contract. Zero new tests is a normal result. Extend an existing case first. Never use a real sleep.
- Judge model choices with [synthetic evals](evals/README.md). Pair cases that look similar but require different outcomes. Check the tool, destination, cited fact and forbidden effect. Use an offline run for the mechanics. A quality claim needs actual model output.
- Exercise deterministic behavior at the cheapest layer that can disprove it. A real database is useful for transaction races. An in-memory frame is enough for a malformed protocol response. Test the public result and persisted effects. Avoid copying implementation branches, prompt wording, generated schemas, type guarantees or lists of flags into tests.
- Synchronize on an observable event. Use `testing/synctest` for isolated Go timers. Reserve wall timeouts for bounding a hang. Compare repeated `-benchmem` samples for performance claims. Never chase a target deletion count or coverage percentage.
- Run the affected packages first. Before a backend rollout, use `go vet ./...`, `go test -race ./...` and relevant contract and Compose checks from [the README](README.md#development). The Compose scripts prepare local files, so use a clean isolated source copy. Check migrations on a disposable database and verify a restorable backup before modifying the running stack.

These practices adapt the [T3 Code contributor guide](https://github.com/pingdotgg/t3code/blob/main/AGENTS.md) and [testing guidance](https://github.com/pingdotgg/t3code/blob/main/docs/internals/15_testing.md) to Waddleby's agent and Go boundaries.
