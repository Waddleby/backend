# 09 · Gate each provider write on a tested receipt

**Proposed.** No live write connector is qualified yet. Use a fake send adapter to build and test the entire operation lifecycle. For Gmail prepare a local reply and open the source thread. For Calendar present an event diff and deep link. For Slack prepare text and open the conversation. For purchases and browser forms the owner always completes the final step. A handoff is not proof of completion.

Qualify a specific provider, account type and endpoint only after proving stable request correlation, positive receipt lookup, uncertainty behavior, payload matching and the retry window. Record those fixtures in a versioned broker allowlist. A generated Message-ID, timeout or negative search result alone proves nothing. Without a receipt, reconcile read-only or ask the owner to verify. Never resend automatically after an ambiguous write.

This trades autonomy for a testable guarantee that the system will not silently repeat an uncertain effect. [State transitions](../state-machines.md) apply even if a provider later supports idempotency.
