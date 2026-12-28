#!/bin/sh
# Two disposable, uniquely named Compose projects. Never mount the main volume.
set -eu
cd "$(dirname "$0")/.."
umask 077
python3 deploy/prepare.py
tmp="$(mktemp -d)"
name="assistantcheck$(python3 -c 'import secrets; print(secrets.token_hex(8))')"
cluster=source
prebuilt=
if [ "${WADDLEBY_PREBUILT:-0}" = 1 ]; then prebuilt='-f deploy/compose/prebuilt.yaml'; fi
compose() {
    # shellcheck disable=SC2086
    docker compose -p "${name}${cluster}" -f compose.yaml -f deploy/compose/checks.yaml $prebuilt "$@"
}
cleanup() {
    # GitHub discards the whole machine.
    if [ "${RUNNER_ENVIRONMENT:-}" = github-hosted ]; then return; fi
    for cluster in source target; do
        compose down -v --rmi local --timeout 15 || echo "Failed to remove ${name}${cluster}" >&2
    done
    python3 -c 'import shutil,sys; shutil.rmtree(sys.argv[1])' "$tmp"
}
trap cleanup EXIT
trap 'exit 1' INT TERM
admin() {
    compose exec -T postgres psql -X -v ON_ERROR_STOP=1 -U postgres -d assistant "$@"
}
bootstrap() {
    compose up -d --wait postgres
    test "$(compose exec -T postgres id -u)" = 999
    compose run --rm -T --no-deps migrate
}
compose build migrate
bootstrap
test "$(admin -Atc "SELECT count(*) FROM pg_roles WHERE rolname IN ('app_login','work_login','queue_login')")" = 0
test "$(admin -Atc "SELECT to_regnamespace('pgboss') IS NULL")" = t
chat="$(admin -Atc 'SELECT id FROM assistant.topics WHERE is_chat')"
test -n "$chat"
admin <deploy/checks.sql
admin <deploy/seed-restore.sql
# Make the source identity distinct so a database-only restore must fail.
admin -c "UPDATE assistant.chat_automation SET identity_key='identity/'||encode(sha256(convert_to('Name: Test'||chr(10)||'Color: Lake'||chr(10),'UTF8')),'hex')||'.md',identity_rev=1 RETURNING identity_key" -Atq > "$tmp/key"
mkdir -p "$tmp/files/identity"
printf 'Name: Test\nColor: Lake\n' > "$tmp/files/$(cat "$tmp/key")"
tar -C "$tmp/files" -cf - . | compose run --rm -T --no-deps archive -xf -
compose run --rm -T --no-deps archive >"$tmp/content.tar"
compose restart postgres
bootstrap
test "$(admin -Atc 'SELECT id FROM assistant.topics WHERE is_chat')" = "$chat"
compose run --rm -T --no-deps dump > "$tmp/backup.dump"
cluster=target
compose build migrate
# Exercise an upgrade with two queued messages and a nonempty legacy
# namespace before reusing this disposable cluster for restore.
compose up -d --wait postgres
admin < migrations/001.sql
{
    echo 'BEGIN;'
    while read -r sum file; do
        if [ "$file" = 001.sql ]; then
            echo "UPDATE assistant.schema_versions SET checksum='$sum' WHERE version=1;"
            continue
        fi
        cat "migrations/$file"
        echo "INSERT INTO assistant.schema_versions(version, checksum) VALUES (${file%.sql}, '$sum');"
        [ "$file" != 013.sql ] || break
    done < migrations/SHA256SUMS
    cat <<'SQL'
CREATE TABLE pgboss.keep_this(id int);
WITH pending AS (
    INSERT INTO assistant.messages(topic_id, author, body)
    SELECT id, 'owner', 'upgrade' FROM assistant.topics WHERE is_chat RETURNING id
)
INSERT INTO assistant.chat_entries(message_id,seq,state) SELECT id,1,'queued' FROM pending;
-- The old notebook overwrites the first forget, leaving only the second.
WITH pending AS (
    INSERT INTO assistant.messages(topic_id, author, body)
    SELECT id, 'owner', 'second question' FROM assistant.topics WHERE is_chat RETURNING id
)
INSERT INTO assistant.chat_entries(message_id,seq,state) SELECT id,2,'queued' FROM pending;
UPDATE assistant.chat_memory SET context_floor=2,version=5,
 notes='[{"id":"e29bc86c-5895-42ed-b22f-ec684744bc15","body":"Fixture seat","after":1}]';
UPDATE assistant.sync_clock SET head=2;
COMMIT;
SQL
} | admin
test "$(admin -Atc 'SELECT count(*) FROM assistant.chat_outbox')" = 2
# Advance the same legacy snapshot to the last release before the new
# approval format. A pending card, an unspent approval, a lost receipt
# and historical success must survive the upgrade in distinct states.
{
    echo 'BEGIN;'
    while read -r sum file; do
        [ "${file%.sql}" -gt 13 ] || continue
        cat "migrations/$file"
        echo "INSERT INTO assistant.schema_versions(version, checksum) VALUES (${file%.sql}, '$sum');"
        [ "$file" != 033.sql ] || break
    done < migrations/SHA256SUMS
    cat <<'SQL'
SET LOCAL search_path=assistant,public;
INSERT INTO connector_accounts(id,account,operations) VALUES ('google','before@example.org',ARRAY['create_email']);
WITH messages_to_migrate AS (
 INSERT INTO messages(topic_id,author,body) SELECT id,'assistant',kind FROM topics
 CROSS JOIN unnest(ARRAY['pending','approved','unknown','completed']) kind WHERE is_chat
 RETURNING id,topic_id,body
), cards AS (
 INSERT INTO chat_requests(topic_id,message_id,proposal,target_rev,state,resolved_at)
 SELECT topic_id,id,'{"tool":"connector_write","operation":"create_email"}',0,
   CASE WHEN body='pending' THEN 'pending' ELSE 'approved' END,
   CASE WHEN body<>'pending' THEN now() END FROM messages_to_migrate
 RETURNING id,message_id
)
INSERT INTO connector_writes(request_id,connector,account,state)
 SELECT c.id,'google','before@example.org',m.body FROM cards c JOIN messages_to_migrate m ON c.message_id=m.id;
-- A local change that still waits for approval, and an answer with its hidden echo.
INSERT INTO chat_requests(topic_id,message_id,proposal,target_rev)
 SELECT topic_id,id,'{"tool":"create_topic","title":"Old card"}',0 FROM messages WHERE body='upgrade';
INSERT INTO chat_requests(topic_id,message_id,proposal,target_rev,state,resolved_at,answer,legacy_turn_id)
 SELECT a.topic_id,a.id,'{"tool":"ask_feedback","detail":"Which?"}',0,'answered',now(),'Two',b.id
 FROM messages a,messages b WHERE a.body='upgrade' AND b.body='second question';
-- A permission the owner answered in their own words.
INSERT INTO chat_requests(topic_id,message_id,proposal,target_rev,state,resolved_at,answer)
 SELECT topic_id,id,'{"tool":"ask_permission","detail":"May I?"}',0,'answered',now(),'Only this once' FROM messages WHERE body='upgrade';
COMMIT;
SQL
} | admin
# Seed each class of owner content immediately before conversion.
{
    echo 'BEGIN;'
    while read -r sum file; do
        [ "${file%.sql}" -gt 33 ] || continue
        cat "migrations/$file"
        echo "INSERT INTO assistant.schema_versions(version, checksum) VALUES (${file%.sql}, '$sum');"
        [ "$file" != 100.sql ] || break
    done < migrations/SHA256SUMS
    cat <<'SQL'
SET LOCAL search_path=assistant,public;
UPDATE chat_automation SET assistant_name='Indigo',assistant_color='Ember',identity_rev=2;
-- One topic and one task from before models could read them, next to ordinary ones.
INSERT INTO topics(slug,name,in_workspace,codex_visible,creation_reason) VALUES
 ('fixture-private','Private topic',true,false,'Fixture'),('fixture-open','Open topic',true,true,'Fixture');
INSERT INTO chat_tasks(id,topic_id,title,codex_visible,state)
 SELECT gen_random_uuid(),t.id,v.title,v.visible,v.state FROM topics t JOIN (VALUES
 ('fixture-private','a private topic',true,'done'),('fixture-open','b private task',false,'open'),
 ('fixture-open','c open task',true,'open')) v(slug,title,visible,state) USING(slug);
INSERT INTO personal_skills(topic_id,origin,title,body)
 SELECT topic_id,id,'Guide','Compare routes' FROM messages WHERE body='upgrade' LIMIT 1;
WITH doc AS (
 INSERT INTO chat_documents(topic_id,message_id,title,body,rev)
 SELECT topic_id,id,'Plan','Current plan',2 FROM messages WHERE body='upgrade' LIMIT 1 RETURNING *
)
INSERT INTO document_history(document_id,rev,title,body,message_id,saved_at)
 SELECT id,1,title,'First plan',message_id,now() FROM doc;
WITH bytes AS (SELECT convert_to(repeat('data',17000),'UTF8') AS raw)
INSERT INTO chat_files(id,topic_id,name,kind,digest,original,excerpt,preview,clipped)
 SELECT id,topic_id,'Sample.pdf','pdf',encode(sha256(raw),'hex'),raw,'Excerpt','preview',false FROM messages,bytes WHERE body='upgrade' LIMIT 1;
COMMIT;
SQL
} | admin
compose run --rm -T --no-deps migrate
test "$(admin -Atc 'SELECT count(*) FROM assistant.content_files')" -ge 8
test "$(admin -Atc "SELECT part_hashes[2]=sha256(convert_to(repeat('data',616),'UTF8')) FROM assistant.chat_files")" = t
echo 'PASS existing identity, notebook, skill, both editions and multipart file migrated'
test "$(admin -Atc "SELECT string_agg(r.state||'/'||(r.proposal->>'status'),',' ORDER BY m.body) FROM assistant.chat_requests r JOIN assistant.messages m ON m.id=r.message_id WHERE r.proposal->>'status' IS NOT NULL")" = "approved/expired,approved/done,cancelled/expired,approved/unknown"
echo 'PASS 168 closes old approvals and keeps what happened to them'
test "$(admin -Atc "SELECT string_agg(r.state,',' ORDER BY r.state) FROM assistant.chat_requests r JOIN assistant.messages m ON m.id=r.message_id WHERE m.body='upgrade'")" = "answered,answered,cancelled"
test "$(admin -Atc "SELECT count(*) FROM assistant.chat_requests WHERE proposal->'earlier'->>'answer'='Only this once' AND answer IS NULL")" = 1
echo 'PASS 155 closes old local approvals and keeps answers'
test "$(admin -Atc "SELECT string_agg(name||'/'||in_workspace,',' ORDER BY name) FROM assistant.topics WHERE slug LIKE 'fixture-%'")" = "Open topic/true,Private topic/false"
test "$(admin -Atc "SELECT string_agg(k.title||'/'||k.state,',' ORDER BY k.title) FROM assistant.chat_tasks k JOIN assistant.topics t ON t.id=k.topic_id WHERE t.slug LIKE 'fixture-%'")" = "a private topic/cancelled,b private task/cancelled,c open task/open"
test "$(admin -Atc "SELECT string_agg(title,',') FROM assistant.context_sources WHERE kind='topics'")" = "Open topic"
echo 'PASS 156 keeps private topics and tasks away from the model without deleting them'
test "$(admin -Atc "SELECT count(*) FROM assistant.chat_entries WHERE state='queued' AND steer_until=seq")" = 2
test "$(admin -Atc "SELECT EXISTS(SELECT FROM assistant.memory_records n JOIN assistant.chat_memory m ON n.book=m.chat_id
    WHERE n.id='e29bc86c-5895-42ed-b22f-ec684744bc15' AND n.content_key='memory/'||encode(sha256(convert_to('Fixture seat','UTF8')),'hex')||'.md' AND n.after_seq=1 AND n.origin='owner'
      AND n.revision=5 AND m.version=5 AND m.context_floor=2 AND n.ref IS NOT NULL)")" = t
test "$(admin -Atc "SELECT to_regclass('pgboss.keep_this') IS NOT NULL")" = t
test "$(admin -Atc "SELECT to_regclass('assistant.chat_outbox') IS NULL")" = t
# Restore into an empty database with role grants from the second bootstrap.
admin -c 'CREATE DATABASE restored TEMPLATE template0'
compose exec -T postgres pg_restore -U postgres -d restored --no-owner --exit-on-error --single-transaction < "$tmp/backup.dump"
admin -d restored <deploy/checks.sql
test "$(admin -d restored -Atc 'SELECT id FROM assistant.topics WHERE is_chat')" = "$chat"
admin -d restored <<'SQL'
SET search_path = assistant,public;
DO $$
BEGIN
    IF (SELECT count(*) FROM messages WHERE body='fixture only') <> 1
       OR (SELECT max(ordinal) FROM forget_journal) IS DISTINCT FROM 1
       OR NOT EXISTS (SELECT FROM persona_revisions p JOIN files f ON (f.id,f.rev)=(p.image_id,p.image_rev)
                      JOIN blobs b USING(digest) WHERE p.name='Robin' AND b.bytes='avatar-bytes')
       OR NOT EXISTS (SELECT FROM attachments a JOIN files f ON (a.file_id,a.file_rev)=(f.id,f.rev)
                      JOIN blobs b USING(digest) WHERE b.bytes='attached-bytes')
    THEN RAISE EXCEPTION 'restore lost data'; END IF;
END $$;
SQL
# Rehearse cutover while no clients can reach this disposable cluster.
compose exec -T postgres psql -X -v ON_ERROR_STOP=1 -U postgres -d postgres <<'SQL'
ALTER DATABASE assistant RENAME TO bootstrap;
ALTER DATABASE restored RENAME TO assistant;
SQL
if compose run --rm -T --no-deps migrate >"$tmp/incomplete" 2>&1; then
    echo "incomplete restore accepted" >&2
    exit 1
fi
grep -q 'verify owner files' "$tmp/incomplete"
compose run --rm -T --no-deps archive -xf - < "$tmp/content.tar"
echo "PASS missing content rejected and archive restored"
compose run --rm -T --no-deps migrate
test "$(admin -Atc 'SELECT id FROM assistant.topics WHERE is_chat')" = "$chat"
# Use TCP and SCRAM for real role checks, including a successful query before denial.
compose run --rm -T --no-deps --entrypoint /bin/sh \
    -v "$PWD/private/chat_db:/run/secrets/chat_db:ro" \
    -v "$PWD/private/runtime_db:/run/secrets/runtime_db:ro" \
    -v "$PWD/private/broker_db:/run/secrets/broker_db:ro" dump -eu <<'SHELL'
export PGHOST=postgres PGDATABASE=assistant
login() {
    export PGUSER="$1_login"
    export PGPASSWORD="$(cat "/run/secrets/${1}_db")"
}
login broker
test "$(psql -XAtc 'SELECT count(*) FROM assistant.blobs')" = 2
for role in chat runtime; do
    login "$role"
    test "$(psql -XAtc 'SELECT count(*) FROM assistant.topics')" = 2
    if psql -X -v VERBOSITY=verbose -Atc 'SELECT count(*) FROM assistant.blobs' 2>/tmp/denial; then
        echo "unexpected $role access" >&2
        exit 1
    fi
    grep -q '42501:' /tmp/denial
done
SHELL
# Corrupt only the disposable target after all restore checks have finished.
admin -c "UPDATE assistant.schema_versions SET checksum = 'altered' WHERE version = 2"
if compose run --rm -T --no-deps migrate >"$tmp/drift" 2>&1; then
    echo 'migration accepted an altered checksum' >&2
    exit 1
fi
grep -q 'missing or inconsistent migration 002.sql' "$tmp/drift"
admin -c 'DELETE FROM assistant.schema_versions WHERE version = 1'
if compose run --rm -T --no-deps migrate >"$tmp/missing-version" 2>&1; then
    echo 'migration accepted a missing version row' >&2
    exit 1
fi
grep -q 'missing or inconsistent migration 001.sql' "$tmp/missing-version"
echo 'PASS migration, restart, second-cluster restore, Chat ID, files and logins'
