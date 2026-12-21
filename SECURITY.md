# Reporting security issues

Please [report a vulnerability privately](https://github.com/Waddleby/backend/security/advisories/new). If private reporting is unavailable, contact a maintainer privately to arrange a secure channel. Keep sensitive details out of public issues, pull requests and discussions.

Include the affected commit or image version, installation method, expected and actual behavior, and the smallest reproduction you can provide using fictional data. Describe the impact on the owner and what access the reporter needed. Remove login links, request headers, tokens, pairing codes, chat content, hostnames and account identifiers. Do not attach a real database, content archive, setup bundle or complete log.

The project currently maintains the latest revision of `main`. When reporting a regression, include the last revision that worked if known.

## Operating a private installation

Use a private network, HTTPS, and the [deployment guide](deploy/web.md). Restrict access to the API and the first-run logs. Anyone with access to the enrollment password may be able to claim a new workspace. Keep the model provider, database and integration credentials separate.

Only authorize connectors and permissions you recognize. Review the account, recipient and exact arguments before approving an external change. If an outcome is uncertain, confirm it with the provider before retrying.

If you suspect a credential was disclosed, revoke it with its issuer, remove affected devices and check recent activity. Keep a [verified backup](deploy/content.md) and protect it like the original installation.
