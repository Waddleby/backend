# 08 · Offer personal ChatGPT sign-in first

**Proposed.** For an individual running their own Linux installation, the native apps first offer ChatGPT device-code login managed by Codex. An API key is an explicit alternative. The agent owns the model credential. The worker receives only account status, limits and usage. No silent fallback to another account or billing mode.

[OpenAI's app-server authentication guidance](https://developers.openai.com/codex/app-server) permits continuing this sign-in in local or open-source apps and excludes commercial or hosted services. It recommends migration to Sign in with ChatGPT. [OpenAI's automation guidance](https://developers.openai.com/codex/auth) recommends API keys for automation. Explain both during enrollment. Require explicit personal-use confirmation before starting a login. Disable the flow outside that scope. The project relay never handles Codex authentication. Revisit the supported partner path before contemplating any hosted service.

The box must honor plan limits shared with the owner's other Codex usage. Background work needs a fresh allowance snapshot and a separate token reservation. Show rate-limit blocks in Activity, keep scheduled deterministic actions alive and never consume reset credits automatically. An API key avoids dependence on personal plan windows but requires a separate billing budget.
