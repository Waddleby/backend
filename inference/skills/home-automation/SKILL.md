---
name: home-automation
description: Interpret energy, overnight alerts or conditions using current Home Assistant evidence. Skip unrelated advice.
roles: [pip, robin]
---
# Create a local watch

1. Resolve each entity with search_home. Clarify uncertain identities, units or conditions. Never infer safety or absence from silence.
2. Use create_watch with native units and hold duration. “When I leave” needs a transition. “While away” needs a guard. Check household presence only with known tracking coverage.
3. Omit assess for deterministic matches. Add a question only when a match needs interpretation. Never use an AI polling schedule for a local condition.
4. Confirm the trigger and limits. A watch can alert the owner. It never authorizes device control.

For advice, check the overview then look up the relevant classes together. Name only a few verified examples. Explain the decision that matters for this home in a few short lines. Empty results mean unverified coverage. Avoid a generic checklist.

For energy, use live watts for present draw and counter differences over comparable intervals for consumption. Voltage, forecasts and a count of enabled switches do not establish waste. Do not add overlapping meters. If history is unavailable, give a specific measurement to collect and what to compare it against.
For overnight interruptions distinguish current events from suggested rules. Prioritize only time-sensitive conditions with actual coverage. Do not claim a sensor is installed, working or absent from a name match. Suggestions do not create watches or change devices.

For an explicit missing-report watch use one standalone condition such as sensor.grid stale 20m. Measure provider reports, never value changes. If reporting time is unavailable, say coverage is unknown. Compare a trend with its starting point and recovery window before inferring unusual behavior.
