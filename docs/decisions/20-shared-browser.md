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

A failed job says what stopped it and what it found. If the owner stops a job that waits for them, what it had found becomes the message. Messages from before keep their summary, and their report stays in the session.

While a job runs, the conversation's agent sees the last four messages of its thread, so it knows a change that the owner told the job directly. A job that was stopped before anyone wrote in it stays in the list of sessions.

A research report works the same way. The message keeps the whole report, because the document and the search use it. Later turns only get its first part, up to 900 bytes, and `read_context` opens up to 12,000 characters of the report.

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
| What after a sign-in? | Jay stays on that site, and each changing button needs a confirmation | The service can't know what a button does. The login ends with the job. |

The confirmation covers the exact form, so this is not an exception to exact approval. A site the owner trusts permanently would be one. Then a task could be approved once for an outcome: one site, one submission, the details that count and a time limit. Payments, messages to people, public posts, deletion, uploads, new accounts and changes to passwords or security would still ask.

## Known limits

- The browser service recognizes a submission by its form. A site that sends with scripts only is left to Jay’s instructions until the owner's details, a sign-in or their typing are involved. Then every button waits.
- A page can hide what a button does. The owner sees its words and the form, not its code.
- Entries are hidden by their text. A site that shows them reversed or as a picture gives them to the model.
- Sites see the address of the server and can ask for a human check. The owner does it, never Jay.
