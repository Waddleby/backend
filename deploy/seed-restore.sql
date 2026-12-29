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
INSERT INTO assistant.gateway_receipts(id,state,payload,expires) VALUES (gen_random_uuid(),'pending','example private draft',now()+interval '1 day');
