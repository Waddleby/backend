#!/bin/sh
# Offline test against temporary local PG19 binaries as a non-root user.
# Both databases are fixtures. Never use the installation's PGDATA or network.
set -eu
cd "$(dirname "$0")/.."
root="$PWD"
umask 077
tmp=$(mktemp -d /tmp/assistant-check.XXXXXXXX)
export PGHOST="$tmp" PGUSER=postgres LC_ALL=C
unset PGDATABASE PGPORT PGDATA PGSERVICE PGOPTIONS
cleanup_fixture() {
    if [ -f "$tmp/db/postmaster.pid" ]; then
        pg_ctl -D "$tmp/db" -m fast -w stop >/dev/null || return
    fi
    python3 -c 'import shutil,sys; shutil.rmtree(sys.argv[1])' "$tmp"
}
trap cleanup_fixture EXIT
trap 'exit 1' INT TERM
initdb -D "$tmp/db" -U postgres -A trust -E UTF8 --no-locale >/dev/null
pg_ctl -D "$tmp/db" -l "$tmp/test.log" -o "-k $tmp -c listen_addresses='' -c unix_socket_permissions=0700" -w start >/dev/null || { cat "$tmp/test.log"; exit 1; }
createdb assistant
for key in admin app_db broker_db work_db queue_db dump_db; do
    printf 'fixture-only-%s\n' "$key" >"$tmp/$key"
done
sed -e "s|/run/secrets/|$tmp/|g" -e "s|/bootstrap/schema.sql|$root/schema.sql|g" -e "s|PGHOST=postgres|PGHOST=$tmp|" deploy/migrate.sh >"$tmp/migrate.sh"
sh "$tmp/migrate.sh" >/dev/null
sh "$tmp/migrate.sh" >/dev/null
psql -X -v ON_ERROR_STOP=1 assistant -f checks.sql
psql -X -v ON_ERROR_STOP=1 assistant <<'SQL'
INSERT INTO assistant.topics(slug,name,creation_reason) VALUES ('restore','original','test');
INSERT INTO assistant.messages(topic_id,author,body)
  SELECT id,'owner','fixture only' FROM assistant.topics WHERE slug='restore';
SET search_path TO assistant, public;
INSERT INTO devices(platform,label,public_key) VALUES ('mac','fixture',uuid_send(gen_random_uuid()))
  RETURNING id AS test_device \gset
-- Synthetic byte fixtures test storage, not image decoding.
INSERT INTO blobs(bytes) VALUES ('avatar-bytes'),('attached-bytes');
INSERT INTO files(id,rev,purpose,media_type,size_bytes,digest,uploaded_by)
  SELECT gen_random_uuid(),1,'avatar','image/png',size_bytes,digest,:'test_device'
  FROM blobs WHERE bytes='avatar-bytes' RETURNING id AS test_image \gset
INSERT INTO persona_revisions(id,rev,name,tone,verbosity,proactivity,language,avatar_kind,image_id,image_rev,changed_by)
  SELECT id,2,'Robin','warm','brief','quiet','en','image',:'test_image',1,:'test_device' FROM personas;
INSERT INTO files(id,rev,purpose,media_type,size_bytes,digest,uploaded_by)
  SELECT gen_random_uuid(),1,'attachment','text/plain',size_bytes,digest,:'test_device'
  FROM blobs WHERE bytes='attached-bytes' RETURNING id AS test_file \gset
INSERT INTO attachments(message_id,position,file_id,file_rev)
  SELECT id,0,:'test_file',1 FROM messages WHERE body='fixture only';
INSERT INTO assistant.forget_journal(id,ordinal,target_mac,requested_at,blocked_at,external_checkpoint)
  VALUES (gen_random_uuid(),1,decode(repeat('01',32),'hex'),now(),now(),'fixture');
SQL
pg_dump -U dump_login -d assistant -Fc --no-owner --exclude-schema=pgboss -f "$tmp/test.dump"
createdb -T template0 restored
pg_restore --no-owner --exit-on-error --single-transaction -d restored "$tmp/test.dump"
psql -X -v ON_ERROR_STOP=1 restored -f checks.sql
test "$(psql -XAt restored -c "SELECT count(*) FROM assistant.messages WHERE body='fixture only'")" = 1
test "$(psql -XAt restored -c 'SELECT max(ordinal) FROM assistant.forget_journal')" = 1
test "$(psql -XAt -U app_login restored -c 'SELECT count(*) FROM assistant.topics')" = 2
test "$(psql -XAt restored -c "SELECT count(*) FROM assistant.persona_revisions p JOIN assistant.files f ON (f.id,f.rev)=(p.image_id,p.image_rev) JOIN assistant.blobs b USING(digest) WHERE p.name='Robin' AND b.bytes='avatar-bytes'")" = 1
test "$(psql -XAt restored -c "SELECT count(*) FROM assistant.attachments a JOIN assistant.files f ON (f.id,f.rev)=(a.file_id,a.file_rev) JOIN assistant.blobs b USING(digest) WHERE b.bytes='attached-bytes'")" = 1
if psql -XAt -U work_login restored -c 'UPDATE assistant.policies SET paused=false' >/dev/null 2>&1; then
    echo 'unintended worker access' >&2
    exit 1
fi
echo 'PASS bootstrap twice, dump, restore, topics, persona, avatar, attachment, journal and role checks'
