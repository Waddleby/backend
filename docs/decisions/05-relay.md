# 05 · Publisher runs a minimal push relay

**Proposed.** Start with private TestFlight distribution, subject to provisioning and review. The project publisher operates the relay and holds its APNs key. A custom-signed build can run the same relay with its own identity. The box never holds the publisher's key. Push starts off until paired and explicitly enabled.

The native app registers its APNs token directly with the relay over TLS, bound to an install public key obtained during pairing and a single-use relay challenge. Require proof from the provisioned app before production enrollment. The broker signs requests for only its opaque device handle. Enforce the APNs bundle identifier and environment server-side, deny arbitrary payloads, throttle per install and device, deduplicate request UUIDs for 24 h. Revoke handles on unlink, invalid token or key rotation. Rotate the registration on token changes.

[Apple background updates](https://developer.apple.com/documentation/usernotifications/pushing-background-updates-to-your-app) can be lost. Use an opaque wake only, fetch over authenticated sync and, when allowed, post a local generic notice. No content, subject, badge, account, object ID or URL in APNs. Foreground reconciliation is mandatory. A suspended, disconnected phone can miss a deadline.

The relay sees addresses, app identity, timing and token mapping. Encrypt the mapping, drop raw request logs, purge inactive registrations after 30 days, keep aggregate counts seven days. Publish these terms, incident contact and deletion process before inviting testers. Provisioning, attestation choice and operator funding remain open launch gates.
