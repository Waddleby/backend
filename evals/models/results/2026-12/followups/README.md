# Follow-up tests of December 2026

These compare wordings or steps, not models, so `try` never uses them. The `.jsonl` files have one line per run. Cases, full answers and the prompts are in the archive, under `followups/`.

| Test | Question | Result |
|---|---|---|
| `robin-check-first` | Does Robin look in the account before a follow-up reports? | Probably more often. The file has 147 runs. `b.` in the case name is the wording before, `a1.` and `a2.` are two new versions. A tool was used in 27 of 40 runs before, 49 of 67 with the first version and 36 of 40 with the second. All checks passed in 36, 64 and 39. The cases of the three groups are not the same, and in some no look is needed. |
| `owl-deadlines` | Does Owl keep the time of a promise from a call? | 93 of 94 runs pass with the new wording, 57 of 80 before. The cases are not identical. |
| `lark-wishes` | Do briefs and notices follow saved wishes? | Yes. The automatic checks pass before and after, because readers judged the wishes. |
| Astra writer | Can a cheap model work and Astra write the text? | Not worth it in any role tested. Better instructions are enough for Lark (medium confidence). Long reviews and Main Chat keep Astra. Only in the archive, because its records have another format. |
| Research team | Can one researcher replace the team of planner, researchers, checker and writer? | No, the team stays. On two live questions both graders preferred the written report of the team, 2 to 0. That shows large differences only. Only in the archive, because it used the real web. |
| Pip's name | Can every agent speak as Pip? | Yes. The checks passed for 23 of 23 mail, contact and note cases in the Main Chat, 39 of 41 topic cases and 10 of 10 calls, side questions and files. No blind graders. Only in the archive. |
| Wren's cache | Do longer instructions pay off? | Yes, by calculation. With 18 worked examples the cache was reused after 5 minutes or more in 20 of 33 tries, before in 0 of 32. No serious mistake in 487 graded turns. Only in the archive. |
| Faster chat | How much faster are likely tools at the start, Priority, the new models for topics and calls, and the shared instructions together? | Main Chat 10.5 to 7.3 s (17 cases), topics 20.5 to 6.5 s (3 pairs), calls 11.2 to 6.1 s (4 cases). One run each. Without the time of connected apps. Only in the archive. |
| Danger at home | Does a break-in ring at night? | With the text of pull request 219 in 19 of 20 answers, before in 6 of 10. Harmless events never rang (0 of 48 and 0 of 16). A single window or door without a shared alarm system did not ring with either text (0 of 9 each). Only in the archive. |
| Ultrafast for calls | Is `ultrafast` better than Priority for GPT-6.2 Sol medium? | Not worth it. Short answers take about the same time, long ones with 5 or more steps 8.3 instead of 12.5 s (4 runs each). It costs 1.02 instead of 0.37 credits per answer. The provider reports the tier `default` for all of them, so only the writing speed shows which one was used. The runs had no list of likely tools, which real calls have since beta.14. Only in the archive. |
| First names in calls | Does Pip look before it asks for a surname? | With the list of likely tools in 6 of 6 answers, without it in 2 of 12. With the text of pull request 226 also without the list, 3 of 3. Only in the archive. |
| Browser card | Does Jay work with the new card? | 61 of 62 runs passed with GPT-6.2 Sol medium. Only in the archive. |

## A lesson for the next test

The first rounds of the writer test used rubrics by the author of the new instructions. They favoured those instructions, and an early result was wrong. When you compare wordings, grade without a rubric, or let someone else write it before the instructions exist. Use today's setting as the opponent.
