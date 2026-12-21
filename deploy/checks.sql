-- Run as the migration owner in a disposable database after waddleby migrate.
BEGIN;
SET LOCAL search_path = assistant, public;
DO $$
DECLARE
  t text;
  c uuid;
  ch uuid;
  o uuid;
  f uuid := gen_random_uuid();
  device uuid := gen_random_uuid();
  avatar uuid := gen_random_uuid();
  who uuid;
  next_rev bigint;
  asset_digest bytea;
  attempt uuid;
  new_topic uuid;
  audit uuid;
  utterance uuid := gen_random_uuid();
BEGIN
  IF to_regclass('assistant.chat_outbox') IS NOT NULL
     OR to_regprocedure('assistant.chat_wake()') IS NOT NULL
     OR NOT EXISTS (SELECT FROM pg_trigger WHERE tgrelid='assistant.chat_entries'::regclass
                    AND tgname='chat_bind' AND tgenabled='O')
     OR to_regclass('assistant.chat_running_by_conversation') IS NULL THEN
    RAISE EXCEPTION 'conversation triggers or indexes diverged';
  END IF;
  FOREACH t IN ARRAY ARRAY['policies','grants','credentials','approvals','operations','budgets',
      'persona_revisions','topics','topic_sources','files','blobs','settings_summaries','changes'] LOOP
    IF has_any_column_privilege('assistant_worker',t,'UPDATE, INSERT')
      OR has_table_privilege('assistant_worker',t,'DELETE, TRUNCATE') THEN
      RAISE EXCEPTION 'worker can mutate %', t;
    END IF;
  END LOOP;
  FOREACH t IN ARRAY ARRAY['policies','grants','persona_revisions','topic_sources','files','blobs','changes'] LOOP
    IF has_any_column_privilege('assistant_app',t,'UPDATE, INSERT')
      OR has_table_privilege('assistant_app',t,'DELETE, TRUNCATE') THEN
      RAISE EXCEPTION 'app can bypass owner RPC on %', t;
    END IF;
  END LOOP;
  IF has_any_column_privilege('assistant_worker','blobs','SELECT')
     OR has_any_column_privilege('assistant_app','blobs','SELECT')
     OR has_any_column_privilege('assistant_broker','persona_revisions','UPDATE') THEN
    RAISE EXCEPTION 'file or history privilege wrong';
  END IF;
  IF (SELECT count(*) FROM topics WHERE is_chat AND name='Chat') <> 1 THEN
    RAISE EXCEPTION 'expected one Chat topic';
  END IF;
  BEGIN
    INSERT INTO topics(slug,name,is_chat,creation_reason) VALUES ('other-' || f,'Chat',true,'test');
    RAISE EXCEPTION 'second Chat accepted';
  EXCEPTION WHEN unique_violation THEN NULL;
  END;
  BEGIN
    DELETE FROM topics WHERE is_chat;
    RAISE EXCEPTION 'Chat deleted';
  EXCEPTION WHEN check_violation THEN NULL;
  END;
  IF to_regclass('assistant.tasks_global') IS NULL OR to_regclass('assistant.tasks_in_topic') IS NULL THEN
    RAISE EXCEPTION 'missing task indexes';
  END IF;
  IF (SELECT count(*) FROM commitments WHERE kind='maintenance' AND task_group IS NULL) <> 1 THEN
    RAISE EXCEPTION 'missing maintenance responsibility or exposed as task';
  END IF;
  INSERT INTO devices(id,platform,label,public_key) VALUES(device,'mac','test',uuid_send(device));
  INSERT INTO blobs(bytes) VALUES(uuid_send(avatar)) RETURNING digest INTO asset_digest;
  INSERT INTO files(id,rev,purpose,media_type,size_bytes,digest,uploaded_by)
    VALUES(avatar,1,'avatar','image/png',16,asset_digest,device);
  SELECT id,max(rev)+1 INTO STRICT who,next_rev FROM persona_revisions GROUP BY id;
  INSERT INTO persona_revisions(id,rev,name,tone,verbosity,proactivity,language,avatar_kind,image_id,image_rev,changed_by)
    VALUES(who,next_rev,'Robin','warm','brief','quiet','en','image',avatar,1,device);
  INSERT INTO persona_revisions(id,rev,name,tone,verbosity,proactivity,language,avatar_kind,character_key,palette,motion,image_id,image_rev,changed_by)
    SELECT id,next_rev+1,name,tone,verbosity,proactivity,language,avatar_kind,character_key,palette,motion,image_id,image_rev,device
    FROM persona_revisions WHERE id=who AND rev=next_rev-1;
  IF (SELECT count(*) FROM persona_revisions WHERE id=who AND rev>=next_rev) <> 2 THEN
    RAISE EXCEPTION 'persona history incomplete';
  END IF;
  IF has_any_column_privilege('assistant_worker','credentials','SELECT')
    OR has_any_column_privilege('assistant_app','credentials','SELECT')
    OR has_schema_privilege('assistant_queue','assistant','USAGE')
    OR NOT has_column_privilege('assistant_worker','attempts','lease_until','UPDATE')
    OR has_column_privilege('assistant_worker','attempts','state','UPDATE') THEN
    RAISE EXCEPTION 'role boundary wrong';
  END IF;
  INSERT INTO topics(slug,name,creation_reason) VALUES ('smoke-' || gen_random_uuid()::text,'Fixture','test') RETURNING id INTO ch;
  INSERT INTO commitments(topic_id,kind,origin,owner,state,objective,stop_condition,reporting)
    VALUES (ch,'brief','default','assistant','watching','Brief','Disabled','changes') RETURNING id INTO c;
  IF (SELECT task_group FROM commitments WHERE id=c) IS DISTINCT FROM 'scheduled' THEN
    RAISE EXCEPTION 'missing task projection';
  END IF;
  UPDATE commitments SET state='waiting_user',rev=rev+1 WHERE id=c;
  IF (SELECT task_group FROM commitments WHERE id=c) IS DISTINCT FROM 'waiting_on_you' THEN
    RAISE EXCEPTION 'task did not move';
  END IF;
  UPDATE commitments SET state='working',rev=rev+1 WHERE id=c;
  INSERT INTO occurrences(commitment_id,commitment_rev,trigger_key,cause,initiator,intended_at,due_at,state)
    VALUES(c,1,'daily:2026-10-25T02:30','daily','scheduler',now(),now(),'leased') RETURNING id INTO o;
  UPDATE occurrences SET generation=1 WHERE id=o;
  INSERT INTO attempts(occurrence_id,generation,profile,state,ends_by,ended_at,limits)
    VALUES(o,1,'observe','succeeded',now()+interval '1 min',now(),'{}') RETURNING id INTO attempt;
  BEGIN
    INSERT INTO topics(slug,name,created_by,creation_reason,subject_key)
      VALUES ('bad-' || f,'Missing provenance','agent','test',f::text);
    RAISE EXCEPTION 'agent topic missing originating run';
  EXCEPTION WHEN check_violation THEN NULL;
  END;
  INSERT INTO topics(slug,name,created_by,creation_reason,origin_attempt_id,subject_key,status_line)
    VALUES ('vendor-' || f,'Purchasing','agent','Recurring order',attempt,f::text,'Waiting on vendor')
    RETURNING id INTO new_topic;
  INSERT INTO changes(target_type,target_id,old_rev,new_rev,actor,reason,origin_attempt_id,inverse)
    VALUES ('topic',new_topic,0,1,'agent','Recurring order',attempt,'{"op":"undoCreate"}')
    RETURNING id INTO audit;
  INSERT INTO messages(topic_id,author,body,quiet,change_id)
    SELECT id,'system','Created a topic',true,audit FROM topics WHERE is_chat;
  SET CONSTRAINTS topic_notice IMMEDIATE;
  BEGIN
    INSERT INTO changes(target_type,target_id,old_rev,new_rev,actor,reason,origin_attempt_id,inverse)
      VALUES ('topic',new_topic,1,2,'agent','Unannounced change',attempt,'{"op":"undoStatus"}');
    RAISE EXCEPTION 'missing Chat notice accepted';
  EXCEPTION WHEN check_violation THEN NULL;
  END;
  SET CONSTRAINTS topic_notice DEFERRED;
  BEGIN
    INSERT INTO messages(topic_id,author,body,modality,call_id,utterance_id,transcript_state)
      VALUES(ch,'owner','partial','voice',f,utterance,'partial');
    RAISE EXCEPTION 'persisted partial transcript';
  EXCEPTION WHEN check_violation THEN NULL;
  END;
  INSERT INTO messages(topic_id,author,body,modality,call_id,utterance_id,transcript_state)
    VALUES(ch,'owner','final','voice',f,utterance,'final');
  BEGIN
    INSERT INTO messages(topic_id,author,body,modality,call_id,utterance_id,transcript_state)
      VALUES(ch,'owner','retry','voice',f,utterance,'final');
    RAISE EXCEPTION 'duplicate utterance accepted';
  EXCEPTION WHEN unique_violation THEN NULL;
  END;
  BEGIN
    INSERT INTO occurrences(commitment_id,commitment_rev,trigger_key,cause,initiator,intended_at,due_at,state)
      VALUES(c,1,'daily:2026-10-25T02:30','daily','scheduler',now(),now(),'ready');
    RAISE EXCEPTION 'duplicate occurrence accepted';
  EXCEPTION WHEN unique_violation THEN NULL;
  END;
  BEGIN
    INSERT INTO occurrences(commitment_id,commitment_rev,trigger_key,cause,initiator,intended_at,due_at,state)
      VALUES(c,1,'event:2','event','external',now(),now(),'leased');
    RAISE EXCEPTION 'second lease accepted';
  EXCEPTION WHEN unique_violation THEN NULL;
  END;
  INSERT INTO facts(id,rev,scope_key,claim_key,valid_during,recorded_during,trust,confidence,audience,state)
    VALUES (f,1,f::text,'launch','[2026-01-01,)','[2026-01-01,2026-02-01)','owner',1,'{owner}','accepted'),
           (f,2,f::text,'launch','[2026-01-01,)','[2026-02-01,)','owner',1,'{owner}','accepted');
  BEGIN
    INSERT INTO facts(id,rev,scope_key,claim_key,valid_during,recorded_during,trust,confidence,audience,state)
      VALUES (f,3,f::text,'launch','[2026-01-01,)','[2026-02-02,)','source',1,'{owner}','accepted');
    RAISE EXCEPTION 'contradictory current fact accepted';
  EXCEPTION WHEN exclusion_violation THEN NULL;
  END;
END $$;
ROLLBACK;
