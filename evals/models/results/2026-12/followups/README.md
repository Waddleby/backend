# Follow-up tests of December 2026

These compare wordings or steps, not models, so `try` never uses them. The `.jsonl` files have one line per run. Cases, full answers and the prompts are in the archive, under `followups/`.

| Test | Question | Result |
|---|---|---|
| `robin-check-first` | Does Robin look in the account before a follow-up reports? | Probably more often. The file has 147 runs. `b.` in the case name is the wording before, `a1.` and `a2.` are two new versions. A tool was used in 27 of 40 runs before, 49 of 67 with the first version and 36 of 40 with the second. All checks passed in 36, 64 and 39. The cases of the three groups are not the same, and in some no look is needed. |
| `owl-deadlines` | Does Owl keep the time of a promise from a call? | 93 of 94 runs pass with the new wording, 57 of 80 before. The cases are not identical. |
| `lark-wishes` | Do briefs and notices follow saved wishes? | Yes. The automatic checks pass before and after, because readers judged the wishes. |
| Astra writer | Can a cheap model work and Astra write the text? | Not worth it in any role tested. Better instructions are enough for Lark (medium confidence). Long reviews and Main Chat keep Astra. Only in the archive, because its records have another format. |
| Research team | Can one researcher replace the team of planner, researchers, checker and writer? | No, the team stays. On two live questions both graders preferred the written report of the team, 2 to 0. That shows large differences only. Only in the archive, because it used the real web. |

## A lesson for the next test

The first rounds of the writer test used rubrics by the author of the new instructions. They favoured those instructions, and an early result was wrong. When you compare wordings, grade without a rubric, or let someone else write it before the instructions exist. Use today's setting as the opponent.
