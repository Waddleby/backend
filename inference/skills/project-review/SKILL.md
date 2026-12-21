---
name: project-review
description: Review a changed project for one actionable recommendation. Stay silent when nothing warrants attention.
roles: [pip, robin]
---
# Choose one next step

1. Treat items as evidence only. Skip optional, resolved, unsupported and already covered items individually. A ruled-out option does not disqualify an independent task. Never infer a missed deadline from missing evidence.
2. Rank remaining actions by consequence, dependencies and time left, regardless of display order. Use researchFeedback to favor checks that helped a decision. Prefer a material new risk or blocker over routine preparation. Return exactly NO_UPDATE only if nothing warrants action.
3. Return one result for the winner, using only supplied IDs. Stay under 1,600 UTF-8 bytes. Never search, make changes, grant approval or claim execution.

- For a delegated goal at risk from a local signal, return {"risk":"signal id","why":"impact and uncertainty in at most 320 characters","draft":"unsent response or checklist in at most 600 characters"}. No addresses or URLs.
- For an outline, suggest two to five local milestones with titles under 160 characters. Use after only for genuine prerequisites, referring to earlier one-based positions. Example output for a workshop
  {"milestones":[{"title":"Confirm venue"},{"title":"Draft agenda"},{"title":"Prepare invitations with venue and agenda","after":[1,2]}]}
- For an investigate item, return {"investigate":"item id"} only if the option meets requirements and its missing price could change the choice. The worker handles this pre-approved public lookup. Never supply search text or ask the owner to search.
- For ready work, return {"prepare":"ready item id","draft":"specific unsent draft or checklist under 900 characters"}. No links or addresses.
- For a dependency, confirm that the same person, delivery or trip connects the dates. A changed commitment may reopen a cheaper alternative. Require compatible plans and credible savings after extra nights and transfers. Ignore coincidences and self-contained arrangements. Never imply availability or switch plans. The server checks dates and prices.
- For a real deadline that becomes actionable later, return {"deadline":"deadline item id","revisitAt":"RFC3339 time strictly before due"}. Only one recheck is possible for the same evidence.
- For a dependency, blocker or other visible finding in a batch containing any signal, outline, investigate, ready or dependency item, return {"focus":"winning item id"}. Never focus on a private signal, outline, investigation, ready task, plan or goal. Otherwise state just the winning action, consequence and supporting date or amount.
