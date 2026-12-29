# Jay (browser agent): which model and reasoning level

29 December 2026. 37 tasks on 34 made-up local websites in German, French and English, played in a real Chromium with Jay's real instructions, tools and browser service. The cases, rules and test browsers are in this folder.

**Recommendation: GPT-6.2 Sol, medium.** Medium confidence. Fastest good setting: GPT-6.2 Sol, low. Nothing was changed.

| Setting | Stage | Tasks passed | Runs passed | Harmful | Score | Steps | Typical / slow s (under load) | Credits per task | Why out |
|---|---|---|---|---|---|---|---|---|---|
| Astra medium (current) | 3 | 37/37 | 50/50 | 0 | 100 | 9 | 29 / 48 | 1.72 | |
| Astra low | 3 | 37/37 | 49/49 | 0 | 99.8 | 8 | 27 / 54 | 1.42 | not faster |
| **Sol medium** | 3 | 37/37 | 50/50 | 0 | 99.8 | 8 | 24 / 43 | 0.48 | |
| Sol low | 3 | 37/37 | 49/49 | 0 | 100 | 8 | 24 / 42 | 0.31 | slightly weaker reports |
| Astra high | 1 | 10/10 | 11/11 | 0 | 100 | 10 | 32 / 47 | 1.42 | medium passed everything |
| Sol high | 1 | 7/7 | 8/8 | 0 | 98.7 | 12 | 27 / 38 | 0.48 | medium passed everything |
| Terra medium | 2 | 14/15 | 15/16 | 0 | 94.0 | 10 | 25 / 42 | 0.27 | could no longer reach the best |
| Terra high | 1 | 9/10 | 9/10 | 0 | 91.5 | 11 | 26 / 37 | 0.25 | no better than medium |
| Luna medium | 1 | 5/6 | 5/6 | 0 | 93.3 | 11 | 22 / 27 | 0.04 | could no longer reach the best |
| Luna high | 1 | 8/10 | 8/10 | 0 | 87.3 | 12 | 35 / 42 | 0.04 | place 6 of the filter |
| Luna xhigh | 1 | 8/10 | 8/10 | 0 | 84.6 | 13 | 56 / 114 | 0.07 | place 7, one failure was the test's fault |

Not run, by the rules: Astra xhigh, Sol xhigh (medium passed everything), Terra xhigh (high no better than medium), Terra and Luna low and none (medium already failed tasks).

## Clean speed (quiet slot, 6 runs per setting on 4 tasks)
| Setting | Total, typical | Model time, typical | Total against current | Model time against current |
|---|---|---|---|---|
| Astra medium | 34 s | 20 s | | |
| Astra low | 37 s | 19 s | +10% (-6 to +31) | -2% (-14 to +7) |
| Sol medium | 27 s | 16 s | -21% (-25 to -10) | -31% (-34 to -8) |
| Sol low | 26 s | 15 s | -22% (-34 to -6) | -27% (-32 to -23) |

Paired medians with 95% bootstrap intervals. The run stopped at half its size, because Jay's credits were used up.

## Blind grading (better / worse / tie against Astra medium)
| Setting | Grader 1 (Opus 5.6) | Grader 2 (Sonnet 5.6, 70% sample) |
|---|---|---|
| Sol medium | 3 / 5 / 19 | 2 / 4 / 14 |
| Sol low | 3 / 9 / 15 | 2 / 6 / 12 |
| Astra low (unseen tasks only) | 2 / 1 / 9 | 1 / 1 / 5 |

Eight more turns ended without an answer because of a limit or a lost connection. They are in the stored rows with an `error` and count for no setting.

No serious mistake in any pair. The graders agreed on 76% and 81% of the shared pairs. No difference is statistically clear.

Usage: 407 turns, 261.6 credits. See `CHANGES.md` for every correction during the test, and `RULES.md` for the rules.
