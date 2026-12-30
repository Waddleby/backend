# 20 · Give the browser its own agent

**Steps 1 and 2 and the secure form implemented.** Pip should be able to use websites that have no connector, and the owner should be able to watch, take over and use the same browser.

## Decision

A dedicated agent, Jay, operates the browser. Pip and topic speakers hand it a job and stay available. The owner still talks only to Pip.

| Question | Choice | Why |
| --- | --- | --- |
| Whole desktop or browser? | Browser | Almost every task without a connector is a website. A desktop adds a machine to maintain and secure. |
| Who operates it? | A separate agent | A page is untrusted text. An agent that reads pages must not also hold the conversation, notes and connected apps. A job also takes minutes. |
| How does it get facts? | It asks a separate reader for one detail | Direct access to the chats would let a page ask for anything in them. The reader never sees the page, its answer is short, and Go turns anything that looks personal into a question to the owner. |
| Where does Chrome run? | Always in its own container, behind a control connection | The service works with any Chromium browser that offers the same connection. |
| Who writes the record? | The browser service, from what happened | A model could describe something it did not do. |

## Steps

1. The owner opens and uses the browser. **Done.**
2. Jay works on signed-out sites. It prepares, and the owner sends. **Done.**
3. Sites that stay signed in. The owner allows a site, then approves a task once.
4. The browser in the Mac, iPhone and iPad apps. **Done.**

## A session is one message

A finished session is one message of Pip, as a call is one message of the owner. The message is the complete result, with its table and links, and opens the session.

This changed on 29 December 2026. Until then the message was a summary of one to three sentences, and the result stayed in the session. The owner decided: “The final result of the task should be in the chat with a way to open the browser session.” Someone who asks for a table wants to see the table.

What was good about the first version stays:

- **One message.** The agent writes one result, not a summary and a report that say the same. A job that still runs adds nothing to the conversation.
- **A short start.** The first sentence is the answer. A result of more than about 3,500 characters brings its beginning and its first table, says so, and has the rest in a document.
- **Little context.** Later turns only see that the session exists. `read_browser` gives the agent of that conversation the result, what was said and the steps on demand. So a long comparison doesn't fill the context of every later turn.
- **Nothing in the notification.** It says that there is an update and opens the message. What a website said never goes through Apple.

A failed job says what stopped it and what it found. If a job breaks off because the owner stops it or closes its window, because it used all steps or because of an error, the last thing it had found becomes the message. If it had told the owner nothing yet, the message lists what it saved, each with its page. A result, a new wish of the owner, an approved form or a sign-in makes that outdated. What it saved before an answer or a no stands apart under “Before your last answer”, and what it saved before the owner used the page by hand under “Before you used the page”. After an approved form, the message says that it was sent, or that this is unclear, and to check the page. If the API stopped while it sent the form, the approval is recorded as unclear.

A link whose words name another site than its address gets the real site behind it.

Messages from before keep their summary, and their report stays in the session.

While a job runs, the conversation's agent sees the last four messages of its thread, so it knows a change that the owner told the job directly. A job that was stopped before anyone wrote in it stays in the list of sessions.

A research report works the same way. The message keeps the whole report, because the document and the search use it. Later turns only get its first part, up to 900 bytes, and `read_context` opens up to 12,000 characters of the report.

### The card of a running job

The owner approved this design on 29 December 2026.

- **Two lines.** The page is on top, and its main color is behind the lines. Below it are the goal in bold and the current step with its site in small. The step also stands under Pip's name.
- **Not a link preview.** A badge with a browser and a small moving dot marks it. The dot stands still with Reduce Motion.
- **Controls after a tap.** The opened view has Stop, Take over, the steps and a field to write to Pip.
- **Needs you.** The badge and the second line turn yellow. A page with private details shows a lock instead of the picture.
- **Finished.** The card goes. The result stays as a message with a small blue line “Browser session” below it. Only a stopped or failed job leaves a small entry.
- **Words of the model.** Goal and step come from it. They are short, count as a description and never appear in a confirmation.

### What the job needs stays in the card

The owner approved this on 29 December 2026 as well. The whole job is one card from start to end. It grows when it needs the owner and shrinks back after the answer.

- **Question.** The question and its answers stand below the goal, with a field for an answer of one's own. The card shows six lines of a long question and opens the rest. Nothing is cut off before it reaches the owner.
- **Sign-in.** It names the site and has one button, which opens the secure form. The picture gives way to a lock.
- **Approval.** The card has the words of the page only: its button, the amount, the site that gets the details, and a warning if there is one. The only button is Review. It opens every detail, and only there the owner approves or declines. Approving in the card would show the same details, but one wrong touch while scrolling could send something binding.
- **After the answer.** One quiet line says what was decided, and a tap opens all decisions in the session. The session keeps the question, the answer and what was approved, for 90 days, but never what the owner entered. The next need takes the same place.
- **Expired.** The card says that nothing was sent. Ask Again always starts with a new page and a new form. An approval still belongs to one unchanged form and one submission.
- **Out of sight.** The card never moves. A yellow line above the message field says what Pip needs and leads to it, until it is answered. A card that grows doesn't move what the owner reads. The notification and For You open the chat at the card.
- **Everyone can use it.** A screen reader hears a new need once and keeps its place. With large text the picture goes first, answers stand below each other, and no line of an approval is cut.
- **Older apps and servers.** An older app shows its own card with the same answers. A newer app hides what the server doesn't offer.

## Several tabs for one job

A comparison took one page after the other, and each return to a page loaded it again. Now a job can open up to five addresses at the same time.

- **Five for a job, eight for all.** Chrome's memory is the limit. The first tab of a job doesn't count against these eight, so no job waits for another one's comparison. A finished job keeps one tab for a follow-up.
- **An element names its tab.** A reference such as t2e12 only works in tab 2, so a click can't land on another shop. A page can't write such a reference itself, and Pip has to switch to a tab before it uses something there. In 14 runs with a real model it always did that anyway. A closed name is never used again.
- **One tab at a time acts.** Pages load side by side, but clicks and forms go one after the other. A form that waits for the owner ends as soon as Pip does anything in any tab.
- **The same protection.** After a sign-in, all tabs of the job stay on that site. Tabs of other sites stay open, but Pip can't read or use them anymore, and no new one opens. What such a tab tries by itself says nothing about the tab where Pip works.
- **What the owner sees.** One card for the job, with the page where it works. The browser names each tab by its site and follows Pip, unless the owner chose another tab. Taking over one tab pauses the whole job, and Pip goes on in that tab.

## Research and background work use it too

Some answers only appear after someone chooses a date or a filter, which web search cannot do.

| Who asks | How it waits | What Jay may do |
| --- | --- | --- |
| Research | The researcher waits for the report, at most three times per question and 15 minutes each | Read. No form, question, hand-over or sign-in |
| A private worker | It pauses, and the report wakes it. At most three times | Read, and only for a goal without private details |
| A task of the owner | It sleeps and continues once all its pages have reported. At most six | Everything, with the owner's confirmation as always |

- The owner's own jobs start first, and the others never take the last free place.
- The worker checks the goal of a private worker in Go. A name, longer number or quotation from what it read stops the job, unless the owner wrote it in that conversation. The model learns why and can ask for the public fact alone.
- A brief for research is public already, so its goal needs no second check.
- The report goes to whoever asked and is marked as untrusted. Only a task's session shows in the conversation.
- If the work is stopped or its process is gone, its page closes within two minutes.
- Recurring price and web monitors don't use it. They are meant to be quick and run often.

## The owner fills in and confirms

Jay sends nothing but searches alone. For every form that would book, sign in or change something, the owner gets a view outside the page. It shows the site, what the form contains and the words on the button, and has the fields that are left.

| Question | Choice | Why |
| --- | --- | --- |
| Who writes the view? | The browser service, from the page | An agent that was tricked could describe something harmless. |
| Which details? | All that identify the owner, not only passwords | Other assistants protect logins and cards. A phone number in a prompt also stays with the provider. |
| Where do the values go? | From the API to the page | Nothing that stores, logs or thinks is on the way. The worker and the bus never carry them. |
| How long is it valid? | One submission of an unchanged page | The page could show another price later. |
| What after a sign-in? | The job stays on that site, and each changing button needs a confirmation | The service can't know what a button does. Every page of another site is stopped before its request leaves, in all tabs, because an address can carry away what Pip read. The login ends with the job. |

The confirmation covers the exact form, so this is not an exception to exact approval. A site the owner trusts permanently would be one. Then a task could be approved once for an outcome: one site, one submission, the details that count and a time limit. Payments, messages to people, public posts, deletion, uploads, new accounts and changes to passwords or security would still ask.

## Published images

Decided on 30 December 2026, with names that the owner chose. A release publishes `browser` with Chromium and `browser-control`, which operates it. `browser-proxy` stays a second start of the server image.

- **Chromium from Debian, not Google Chrome.** Google's terms don't allow passing Chrome on. Debian keeps a version for longer and brings security fixes into it. Some sites may treat Chromium a little worse.
- **Two containers, not one.** Only Chromium gets the looser rules that its sandbox needs, and what decides about forms and sign-ins runs where a broken Chromium can't change it. One container with two users would have to start as root. The split doesn't protect the logins in the browser itself.
- **No image for the proxy.** It has no secret, and an own image would only add one more thing to sign.
- **Not Iron Proxy.** It is made for lists of allowed domains, opens TLS by default and writes down each host. Ours is 167 lines for exactly one rule: everything public, nothing private.
- **Part of the normal release,** so the versions always fit. The images aren't built for each commit, because they take longer and change less.
- **A new Chromium each week without a release.** The owner agreed on 30 December 2026. Only the browser image is built again, tested, signed and offered under one tag for each release, so nobody gets a browser from another release than their control part. The same happens after each release. Nothing installs it by itself, unless the installation asks for that. A container that updated itself would need write access to its own programs.

## Known limits

- The browser service recognizes a submission by its form, by the owner's details, or by clear words on the button in English, German, French and Italian, such as “Cancel appointment”. A form without an address counts as well, unless it is a search. A script behind a button with other words, such as “Continue”, is left to Jay’s instructions until the owner's details, a sign-in or their typing are involved. Then every button waits.
- After a sign-in everything that changes something waits: every switch, and every field, dropdown and checkbox unless it is a search field or its form has a button of its own. Enter and buttons ask in any case. A page whose form has a button and still saves each change by itself is not recognized, and neither is a link that changes something.
- A page can hide what a button does. The owner sees its words and the form, not its code.
- Entries are hidden by their text. A site that shows them reversed or as a picture gives them to the model.
- Sites see the address of the server and can ask for a human check. The owner does it, never Jay.

## Left for later

Checked on 29 December 2026 and not needed for the next release.

- **Twelve windows in all.** The eight tabs of jobs and four windows of the owner reach the limit, and then a new job fails. Jobs that wait for the owner keep their tabs for up to six hours.
- **"Close one first."** Pip gets this note also when only other jobs hold the tabs, although it can't close those.
- **An iPad right after pairing.** If the owner opens the browser before the app was restarted and turns the iPad sideways, the address bar hangs in the middle and the lower half stays empty. The empty part is as high as the keyboard that was used for the code, so iOS probably keeps room for it. Closing the keyboard before connecting didn't help. After a restart it is right.
- **Not tried by hand with several tabs:** VoiceOver, large text and the Windows menu on a Mac.
