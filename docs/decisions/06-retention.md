# 06 · Minimize retained data and preserve deletion across restore

**Proposed defaults.** Run broker maintenance daily at 03:00 local. Measure from capture unless specified. User shortening applies immediately. A longer limit cannot resurrect erased data.

| Data | Default maximum |
|---|---|
| Host scratch, rollouts, raw prompts, raw model stream | Attempt lifetime. No permanent prompt logging. |
| Microphone audio, partial transcripts and playback buffers | Device memory only during Call. Server retains the finalized text under ordinary message retention. |
| Unbound uploaded files | 24 hours. Remove abandoned uploads and unreferenced bytes. |
| Persona, avatar and attachment versions | Keep current persona and avatar. Prior versions and reversible diffs last 90 days after supersession, attachments follow their message or draft. An erasure cancels affected undo rights immediately. |
| Presence, tool reply cache | 24 h after last activity or terminal attempt |
| Source bodies, excerpts and assistant hypotheses | 7 days, earlier on forget |
| Source dedupe keys, coverage, manifests, derived briefs, completed run diagnostics, sync references, command results | 30 days. Keep a minimal pointer or watermark where needed to suppress duplicates. |
| Conversation, superseded facts, closed commitments, drafts, decisions and receipts | 90 days after last use or closure. Redact expired content even when a status must survive. |
| Confirmed current facts, active instructions, grants and open obligations | Until replaced, revoked, closed or forgotten. Recheck evidence that expired. |
| Unknown operations | Retain minimal dispatch identity and status until reconciled. Never retain body indefinitely. |
| Encrypted backups | 14 daily snapshots. No unmanaged exports assumed. |
| Forget tombstones | Opaque keyed identifiers until all relevant backups, devices and reimport paths have expired. Default indefinite for active exclusion rules. |

Show the latest 20 runs per routine by default. Retain aggregate cost totals for 90 days. Strip secrets and personal text from diagnostics. A body expiring leaves a dated citation and an unavailable marker. Explicit forget also removes derived text, including chat excerpts. Keep row identities as redacted shells until references are gone, then delete leaves first. The [restore barrier](../threat-model.md) applies even to old snapshots.
