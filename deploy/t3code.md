# T3 Code connector

Pip follows the coding threads in the T3 Code projects you pick. It shows each thread as a card, links to it, and tells you when an agent waits for you. It can only read. You answer questions and approve permission prompts in T3 Code.

## Set it up

1. Include `t3code` in the [app selection](web.md#deploy-connectors), or set `connectors.t3code` with Helm. No client ID or secret is needed. With Helm, `network.gatewayHTTPS` must be on.
2. In T3 Code, open **Settings → Sharing & access** and copy the MCP URL. If Waddleby runs on another computer, turn on T3 Connect first, so that the address is reachable.
3. In Waddleby, open **Settings → Connectors → Add → T3 Code** and paste the URL. The browser opens a page of your T3 Code server that asks what to allow. Choose **Read only**.
4. Pick the projects to share. Nothing is read from a project before that.

A sign-in lasts 30 days and T3 Code can’t extend it. Pip reminds you three days before it ends. Sign in again on the same account to keep your projects and cards.

Waddleby refuses a sign-in that allows more than reading and ends it. Sign in again and choose **Read only**.

## What reaches you

| In T3 Code | In Waddleby |
| --- | --- |
| An agent asks a question or needs a permission | A question in Main Chat after two minutes, with a push. It stays until it is answered, expires or is withdrawn |
| A thread finishes | Its card changes. The next brief can mention it |
| A thread fails | Its card changes and the next brief can mention it |
| The last message asks you to decide something | A message, if Pip’s review agrees that the work can’t go on without you |

For an account in a work area, questions wait for your work hours. During quiet hours the message appears and its push waits.

A question you answer in T3 Code within two minutes never shows up. **Dismiss** hides a question in Waddleby only. The agent keeps waiting.

T3 Code doesn’t send the content of a permission prompt, so Pip can only say which thread needs one.

## Links

The Mac app checks whether T3 Code is installed and otherwise opens `app.t3.codes`. An iPhone or iPad opens the T3 Code app if it is there, or the browser. A web page can’t check, so the web client tries the desktop app, then offers the web app and remembers your choice for that browser. Links are built from the computer and thread IDs. A model can’t change them.

## What is read and stored

The gateway asks for events every 30 seconds and looks at all shared threads every five minutes. It covers threads from the last 14 days. PostgreSQL keeps titles, states, the last message, open questions and pull request links. Messages can contain code, and the ones Pip reads go to your model provider. Commands and file contents are not read.

Unsharing a project removes its threads and closes its questions. Removing the account also ends the session in T3 Code.

A computer that sleeps can’t be reached. Its open cards say so after five minutes and catch up when it is back.
