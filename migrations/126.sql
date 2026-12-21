SET LOCAL search_path=assistant,public;

ALTER TABLE people_projection ADD COLUMN organization text NOT NULL DEFAULT '';
CREATE TABLE relationship_feedback(
 id uuid PRIMARY KEY, correction text NOT NULL, hidden boolean NOT NULL, rev bigint NOT NULL,
 CHECK (char_length(correction)<=240)
);
GRANT SELECT,INSERT,UPDATE ON relationship_feedback TO assistant_chat;

-- Node keys are source identities, never display names. Corrections bind to
-- the exact observation and cannot create a route or modify a provider.
CREATE VIEW knowledge_edges AS
WITH allowed AS (
 SELECT t.id,CASE WHEN t.is_chat THEN 'Main Chat' ELSE t.name END AS name,
 coalesce((SELECT context_floor FROM chat_memory WHERE chat_id=t.id),0) AS floor
 FROM topics t WHERE t.state='active' AND (t.is_chat OR t.in_workspace AND t.codex_visible)
), evidence(topic,src,subject,relation,dst,object,proof,stamp,certainty,basis) AS (
 SELECT a.id,'project/'||a.id,a.name,'involves '||l.kind,'link/'||l.id,l.title,coalesce(nullif(l.connector,''),'Owner')||' · '||l.reference,l.changed_at,'confirmed',l.id::text||l.revision
 FROM allowed a JOIN active_context_links l ON l.topic_id=a.id
 UNION ALL
 SELECT a.id,'project/'||a.id,a.name,'issue','issue/'||i.cluster,coalesce(nullif(i.label,''),i.ref),
 concat_ws(' · ',r.display_label,r.phase,left(r.summary,180)),r.observed,'observed',r.event_id::text
 FROM allowed a JOIN visible_reports r ON r.topic_id=a.id JOIN known_nodes i ON i.id=r.issue
 JOIN chat_entries e ON e.message_id=r.message_id AND e.seq>a.floor
 JOIN messages m ON m.id=e.message_id AND m.erased_at IS NULL
 WHERE NOT r.duplicate AND NOT EXISTS(SELECT FROM visible_reports later JOIN known_nodes n ON n.id=later.issue
 WHERE n.cluster=i.cluster AND NOT later.duplicate AND (later.observed,later.event_id)>(r.observed,r.event_id))
 UNION ALL
 SELECT a.id,'person/'||p.cluster,coalesce(nullif(p.label,''),p.ref),'discussed','issue/'||i.cluster,coalesce(nullif(i.label,''),i.ref),
 concat_ws(' · ',r.display_label,left(r.summary,180)),r.observed,'observed',r.event_id::text
 FROM allowed a JOIN visible_reports r ON r.topic_id=a.id JOIN known_nodes p ON p.id=r.person JOIN known_nodes i ON i.id=r.issue
 JOIN chat_entries e ON e.message_id=r.message_id AND e.seq>a.floor
 JOIN messages m ON m.id=e.message_id AND m.erased_at IS NULL WHERE NOT r.duplicate
 UNION ALL
 SELECT a.id,'person/'||p.cluster,p.label,'listed at','org/'||md5(a.id::text||lower(x.organization)),x.organization,
 'Google Contacts · '||p.ref,max(r.observed),'observed',p.id::text||x.person
 FROM allowed a JOIN known_nodes p ON p.topic_id=a.id AND p.linked JOIN people_projection x ON x.principal=p.account AND x.connector=p.connector AND x.reference=lower(p.ref)
 JOIN visible_reports r ON r.person=p.id JOIN chat_entries e ON e.message_id=r.message_id AND e.seq>a.floor
 JOIN messages m ON m.id=e.message_id AND m.erased_at IS NULL
 WHERE x.organization<>'' GROUP BY a.id,p.cluster,p.label,x.organization,p.ref,p.id,x.person
 UNION ALL
 SELECT a.id,'project/'||a.id,a.name,'decided','decision/'||p.id,p.label,p.detail,p.created_at,'recorded',p.id::text
 FROM allowed a JOIN project_changes p ON p.topic_id=a.id JOIN chat_entries e ON e.message_id=p.message_id AND e.seq>a.floor
 JOIN messages m ON m.id=e.message_id AND m.erased_at IS NULL
 WHERE NOT EXISTS(SELECT FROM project_changes newer WHERE newer.topic_id=p.topic_id AND lower(newer.label)=lower(p.label) AND newer.created_at>p.created_at)
 UNION ALL
 SELECT a.id,'project/'||a.id,a.name,CASE WHEN f.kind='meeting' THEN 'meeting' ELSE 'document' END,'document/'||d.id,d.title,
 'Saved document · version '||d.rev,coalesce(d.updated_at,d.created_at),'recorded',d.id::text||d.rev
 FROM allowed a JOIN chat_documents d ON d.topic_id=a.id JOIN chat_entries e ON e.message_id=d.message_id AND e.seq>a.floor
 JOIN messages m ON m.id=e.message_id AND m.erased_at IS NULL LEFT JOIN chat_files f ON f.id=m.reply_to
 WHERE NOT d.outdated AND NOT d.is_program
 UNION ALL
 SELECT a.id,'project/'||a.id,a.name,'tracks','commitment/'||c.id,c.title,
 CASE c.waiting_on WHEN 'owner' THEN 'Your responsibility' WHEN 'other' THEN 'Waiting on someone else' ELSE 'Follow-up' END,c.updated_at,'recorded',c.id::text
 FROM allowed a JOIN chat_commitments c ON c.topic_id=a.id AND c.state IN ('waiting','due')
 JOIN messages m ON m.id=c.origin AND m.erased_at IS NULL JOIN chat_entries e ON e.message_id=m.id AND e.seq>a.floor
 UNION ALL
 SELECT a.id,'document/'||d.id,d.title,'follow-up','commitment/'||c.id,c.title,'Reviewed meeting notes',s.message_date,'recorded',c.id::text||d.id
 FROM allowed a JOIN chat_commitments c ON c.topic_id=a.id AND c.state IN ('waiting','due')
 JOIN (SELECT cs.*,m.created_at AS message_date FROM commitment_sources cs JOIN messages m ON m.id=cs.message AND m.erased_at IS NULL WHERE cs.kind='Meeting') s ON s.commitment=c.id
 JOIN chat_documents d ON d.message_id=s.message AND d.topic_id=a.id AND d.rev=1 AND NOT d.outdated
 JOIN chat_entries e ON e.message_id=s.message AND e.seq>a.floor
 UNION ALL
 SELECT a.id,'commitment/'||c.id,c.title,'linked work','assignment/'||x.id,x.title,x.source,c.updated_at,'linked',c.id::text||x.id
 FROM allowed a JOIN chat_commitments c ON c.topic_id=a.id JOIN commitment_assignments x ON x.commitment=c.id
 JOIN chat_entries e ON e.message_id=c.origin AND e.seq>a.floor JOIN messages m ON m.id=e.message_id AND m.erased_at IS NULL
 UNION ALL
 SELECT a.id,'task/'||k.id,k.title,'requires','commitment/'||c.id,c.title,'Task plan',k.updated_at,'confirmed',k.id::text||c.id
 FROM allowed a JOIN chat_tasks k ON k.topic_id=a.id JOIN task_plans p ON p.task_id=k.id
 JOIN chat_commitments c ON c.id=ANY(p.requires) AND c.topic_id=a.id AND c.state IN ('waiting','due')
 JOIN chat_entries e ON e.message_id=c.origin AND e.seq>a.floor
 WHERE k.codex_visible AND k.state IN ('open','waiting')
), identified AS (
 SELECT *,md5(jsonb_build_array(topic,src,relation,dst,basis,subject,object)::text)::uuid AS id FROM evidence
)
SELECT i.id,topic AS "topicId",src,subject,relation,dst,object,proof,
 date_trunc('second',stamp) AS observed,certainty,coalesce(f.correction,'') AS correction,coalesce(f.hidden,false) AS hidden,coalesce(f.rev,1) AS rev
 FROM identified i LEFT JOIN relationship_feedback f ON f.id=i.id;
GRANT SELECT ON knowledge_edges TO assistant_chat;


ALTER TABLE program_runs DROP CONSTRAINT program_runs_cadence_check;
ALTER TABLE program_runs ADD CHECK (cadence IN ('once','quarter_hour','hourly','daily'));
ALTER TABLE program_runs ADD COLUMN history jsonb NOT NULL DEFAULT '[]';


ALTER TABLE topics ADD COLUMN managed_paused boolean NOT NULL DEFAULT false,
 ADD COLUMN managed_research uuid REFERENCES chat_schedules(id);
GRANT UPDATE(managed_paused,managed_research) ON topics TO assistant_chat;

