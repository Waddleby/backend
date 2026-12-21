# 07 · Keep assistant as the internal name

**Proposed.** Use `assistant` for the Compose project, CLI and service, `ASSISTANT_` for application settings and `assistant-agent` for the runtime image. Keep the registry namespace configurable. Derive bundle identifiers as `<publisher reverse DNS>.assistant.phone` and `.assistant.mac`.

The publisher and available bundle IDs have not been confirmed. Reserve them before push provisioning. A later marketing name change should not require a migration, env rename or device re-enrollment.
