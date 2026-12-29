# Owner files and recovery

Each installation pairs one PostgreSQL database with one private Compose volume named `content`. Migration 101 exports existing content, verifies every referenced file and commits the new index in the same database transaction. Stop writers before upgrading and keep the old database backup until verified. Use the matching Compose template, migrator, chat and worker. The agent and connectors have no direct access to this volume.

## Layout

Files live under `/var/lib/waddleby/content` inside the chat and worker containers. Each name uses the SHA-256 digest of the exact bytes. Identical content in the same directory shares one file.

| Directory | Authoritative bytes | How to edit |
| --- | --- | --- |
| identity | Assistant name and color in Markdown | Edit Assistant or [IDENTITY.md](profiles.md) |
| memory | One Markdown file per distinct note, including voice, background, standing preferences, examples and suggestions | Memory or [a named Markdown checkout](profiles.md) |
| skills | Personal guides with their titles in Markdown | Review, edit or pause in Memory |
| documents | Current and earlier Markdown editions with titles | Open the document, edit or restore a version |
| attachments | Exact original uploaded bytes | Attach a new version in chat |
| excerpts and previews | Extracted text, JPEG previews and pictures from video calls | Generated during upload. Delete call pictures in the call details |

PostgreSQL commits visibility, links, current file keys, versions, document decision annotations, skill activation, clocks, chat, rules, approvals and job state. It stages incomplete uploads. Operational records such as original messages, delayed notifications and submitted input can independently contain the same text. Bundled role instructions and built-in skills ship with the release.

For an offline directory listing use `docker compose run --rm -T --no-deps archive -cf - . | tar -tf -`. Treat the listing as private too. To match names and editions to files, inspect the index locally. For example:

```sh
docker compose exec -T postgres psql -X -U postgres -d assistant <<'SQL'
SELECT book, category, revision, content_key FROM assistant.memory_records;
SELECT title, rev, content_key FROM assistant.personal_skills;
SELECT title, rev, content_key FROM assistant.chat_documents;
SELECT name, 'attachments/' || digest || '.bin' FROM assistant.chat_files;
SQL
```

Published revisions are immutable. A save writes a temporary file, syncs it and publishes it under its digest before committing the reference. Missing or damaged bytes cause an error. Never overwrite a digest file. Use the editing paths above to preserve review, Undo and cross-device sync. Unreferenced files from rollback or withdrawal are eligible for worker cleanup when a second scan confirms they have been unreferenced for at least five minutes. Publishing the same bytes again resets that grace period. Historical document editions and other live references keep their bytes. Forget does not erase independent copies in messages, exports or backups.

## Paired backup

Keep the same project name and Compose files throughout. Stop all writers, including optional services, for the duration of the two snapshots. Run these commands from the installation directory with a current Compose template. Record which services to resume before stopping.

```sh
set -eu
umask 077
snapshot=private/backup-$(date -u +%Y%m%dT%H%M%SZ)
mkdir "$snapshot"
docker compose ps --services --filter status=running > "$snapshot/services"
docker compose stop
docker compose up -d --no-deps --wait postgres
docker compose run --rm -T --no-deps dump > "$snapshot/workspace.dump"
docker compose run --rm -T --no-deps archive > "$snapshot/content.tar"
(cd "$snapshot" && shasum -a 256 workspace.dump content.tar > SHA256SUMS)
docker compose up -d --no-build --wait $(cat "$snapshot/services")
```

The dump leaves out what waits for your approval. After a restore those requests are gone, and Pip has to ask again. A dump made in another way keeps them, but a restored database ends its open requests by itself, because they may have been decided after the backup. So does a recovery to an earlier point in time, and a replica that takes over. A copy of the whole database volume and a restore of the data alone into the existing tables cannot be recognized. After one of these, run `docker compose exec -T postgres psql -X -U postgres -d assistant -c "DELETE FROM assistant.gateway_receipts WHERE state IN ('pending','expired','changed')"` before you start the gateway.

Protect both private archives together. Back up pairing secrets, credentials and operator configuration separately. A snapshot contains plaintext and may include retired files still awaiting cleanup. Use encrypted storage and apply your retention policy.

## Restore rehearsal

Use a separate empty installation with the matching version, fresh volumes and the required local secrets. Keep external connectors and inference stopped. Verify the backup checksums. Bootstrap PostgreSQL and its logins with the migrator. Restore the dump into a new database, switch the databases and restore the matching files before starting writers. Use only your trusted archive.

```sh
set -eu
(cd "$snapshot" && shasum -a 256 -c SHA256SUMS)
docker compose up -d --wait postgres
docker compose run --rm -T --no-deps migrate
docker compose exec -T postgres createdb -U postgres -T template0 restored
docker compose exec -T postgres pg_restore -U postgres -d restored --no-owner --exit-on-error --single-transaction < "$snapshot/workspace.dump"
docker compose exec -T postgres psql -X -v ON_ERROR_STOP=1 -U postgres -d postgres <<'SQL'
ALTER DATABASE assistant RENAME TO bootstrap;
ALTER DATABASE restored RENAME TO assistant;
SQL
docker compose run --rm -T --no-deps archive -xf - < "$snapshot/content.tar"
docker compose run --rm -T --no-deps migrate
```

The final migration rechecks every referenced file, even at the current schema version. Stop on error. Confirm owner identity, a scoped note, historical editions and a downloaded file before returning the installation to service. Run `sh deploy/smoke.sh` in an isolated checkout for a synthetic rehearsal including a missing archive.
