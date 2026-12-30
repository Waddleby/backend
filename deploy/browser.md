# Browser

An optional Chromium on your server that you open in Waddleby. You can browse in it and stay signed in to websites. Pip uses it too, in windows of its own that start signed out.

## Turn it on with Compose

```sh
python3 deploy/prepare.py
docker compose -f compose.yaml -f deploy/compose/browser.yaml up -d --wait
```

Put `deploy/compose/browser.yaml` before the Caddy overlay in `COMPOSE_FILE`. Preparation adds two secrets, `browser_token` and `chrome_token`. Afterwards the web client shows **Browser** next to Artifacts. Set aside about 1 GB of memory and 1.5 GB of disk. The limit for the browser is 2 GB of memory. From a source checkout, add `--build`.

For Kubernetes see the [Helm guide](helm/waddleby/README.md#browser).

## The three containers

| Container | Image | Does | Can reach |
| --- | --- | --- | --- |
| `browser` | `ghcr.io/waddleby/browser` | Runs Chromium with its own sandbox, and a relay that asks for a token | The proxy |
| `browser-control` | `ghcr.io/waddleby/browser-control` | Operates it, streams its windows and decides who controls each one | The browser. The API and the worker connect to it |
| `browser-proxy` | `ghcr.io/waddleby/backend` | Forwards web traffic and refuses every address that isn’t public | The web, ports 80 and 443 |

All three belong to a release and carry its version. They run while the browser is turned on. Chromium starts when someone needs it, and all jobs share it.

Chromium’s control connection has no password, and whoever reaches it has all your logins. The relay is the only way in, and only `browser-control` knows its token. The proxy checks the address it connects to, so a name can’t resolve to something else in between. It sees which sites you open but doesn’t decrypt them. Sites see your server’s own address.

If your server has a public address of its own that the browser must not open, list it in `WADDLEBY_BROWSER_BLOCKED_NETWORKS`, such as `203.0.113.7/32`.

## Chrome’s sandbox

Docker’s default rules stop Chrome from creating its sandbox. [seccomp.json](browser/seccomp.json) is Docker’s profile with one addition: a process may create user, process and network namespaces. Chrome never starts without its sandbox. The container tries it at its start. If the host blocks it, `browser` stays unhealthy and its log says why. Everything else in Waddleby works. Then check three things:

1. The profile is loaded.
2. The host allows user namespaces: `sysctl user.max_user_namespaces` is not `0`.
3. **On Ubuntu 23.10 and later,** the container has an AppArmor profile. Docker and containerd give it one, but kind and similar clusters inside a container don’t. For such a test cluster, turn the protection off on the host with `sysctl kernel.apparmor_restrict_unprivileged_userns=0`. It applies to all programs of that host, so don’t do it on a server that you use for other things.

[seccomp.py](browser/seccomp.py) rebuilds the profile.

## What Pip does in it

Ask for something that needs a website, such as a free table on Saturday. Pip works on it in the browser while you go on talking. One card in the conversation shows the page and what Pip does. When Pip needs an answer, a sign-in or an approval, the same card asks for it. Tap the card to see the page live, take over or stop. Afterwards the steps stay as a replay, with pictures for seven days. After 90 days a finished job is deleted with its steps, questions and decisions. Its result stays in the chat. Jobs from before this version are kept if their message only has a summary.

- Every job has a window of its own without any of your logins. The part of Pip that operates the browser sees the job and the pages, not your conversation, notes or connected apps.
- It searches, filters and sets dates, numbers and choices. Names, contact details, messages, logins and codes are yours alone. It doesn’t know them, and the browser blocks the fields it recognizes. Every button that submits something, other than a search, waits for you. A site can hide a button’s purpose in its scripts. If the button has clear words, such as “Cancel appointment”, or its form says nothing about where it goes, it waits for you as well. After a sign-in, everything else that changes something waits too, because many pages save at once. Pip can still type into a search field and fill in a form with a button of its own. Enter and the button then ask.
- **Three things the browser can’t recognize:** a form with a button that saves each change anyway, a link that changes something, and before a sign-in a button such as “Continue” that sends something by script. There only Pip’s instructions apply. Without a sign-in such a site still lacks your details.
- If a site needs a detail such as the number of people, a separate reader looks it up in the conversation and returns only that detail. Email addresses, links, phone numbers and account numbers never leave this way. Whatever looks like a full name, a street address, a postcode or a year of birth becomes a question to you. Each shared detail is a step of its own.
- Take over at any time. The job waits and goes on when you give the window back.
- Say what to change while it works, or ask a follow-up within ten minutes, and Pip continues on the same page. **Stop** ends the job and closes its page.

### Confirm and fill in

When a form is ready to send, the card asks you to fill in what is left and to confirm. This also works for sign-ins.

1. The browser service reads the site, the labels, what is already set and the words on the button from the page. Pip only points at the button. You see every field that is still empty, also the ones Pip would leave out.
2. What you enter goes from your device through the API to the page. It is not stored or logged, and Pip never gets it.
3. The service compares the page with what you saw. If the site, a date, a price or the button is different, nothing is sent and you are asked again.
4. It presses the button once. A second device or a repeated request sends nothing.

Afterwards the service hides your entries in the text and pictures it gives to the model, also where the site repeats them. A site can still show a detail in a form that it doesn’t recognize. Nothing in a PDF can be hidden, so Pip no longer looks at one, and you open it yourself. From then on, and after a sign-in, every button that could change something needs you to confirm it. The login is forgotten with the job’s window.

#### The job stays on a site that knows you

What Pip reads in your account must not leave with the next address it goes to. So from a certain moment the job stays on one site. The service stops every page of another site before its request leaves, in all tabs of the job. That covers links, forms, scripts, redirects and new tabs. Pip can’t go back to an earlier page of another site either.

| From this moment | The job stays on |
| --- | --- |
| You sign in, or fill in any field of a form | The site where that leads |
| You click or type in the page yourself, or Pip hands it to you | The site where you hand it back |
| You allow the address of another site | That site |

- **A site** is a registered domain with its subdomains, such as `shop.example` with `login.shop.example`. Customers of a shared host, such as `a.github.io` and `b.github.io`, are separate sites.
- **Sign-in services** still work. A sign-in can go back to the site that sent you there, and the confirmation names it. Sites in between may only redirect. If one of them has to show a page, take over. Once Pip has read a page, the way back is closed until you confirm the next button.
- **Another site** needs your word. Pip asks once, with the full address that would be sent. If you allow it, it opens in a new tab, and the tabs and the login from before are gone. What Pip read before could be used there, so look at the address.
- **You see it** as a step, such as “Blocked other.example. You’re signed in to shop.example”. The page stays as it was.
- **While you control a tab** you can go anywhere, and the job waits.
- **Not covered:** what a site itself loads or sends in the background, such as pictures, frames, statistics, prefetched pages and WebSockets. Pip can’t use a frame of another site. The service also can’t tell if you sign in with another device, such as with a QR code, while you only watch. Take over for that.

You do payments with a card, passkeys and checks for humans on the page itself. The web client and the Mac, iPhone and iPad apps all show jobs, the live page and the form.

Research, private background checks and tasks can use the browser too, when an answer needs a date, a filter or a calculator. For research and background checks it only reads. Your own jobs go first.

Up to three jobs run at the same time, each with its own cookies, and further ones wait. A job that compares sites can open up to five tabs at once, and all jobs together eight. The browser shows each with its site, and follows Pip to the tab where the job goes on. Set `WADDLEBY_BROWSER_JOBS`, or `browser.jobs` with Helm, to a number from 1 to 6. More jobs use more of your plan and of Chrome’s memory.

What Pip finds on the way, asks or needs confirmed stays with the job. You see and answer it in the browser or on the card. The conversation gets the start and the result. The result is one message with everything you asked for, such as a table with links, and it opens the session with all steps. If it is too long for a message, the message has the beginning and says that a document has the rest. If a job breaks off, you still get what it had found, or that a form was sent. Pip’s main agent only sees that there is a session, and opens it when a question needs it.

| Window | Closes |
| --- | --- |
| A finished job | After ten minutes without a follow-up, when you close it, or when three newer ones are finished |
| A stopped job | Right away |
| A job that waits for you | After six hours. The card says that the request expired. Within a week you can have Pip ask again, with a new page |
| One you opened, or took over and kept | When you close it |

Set `WADDLEBY_BROWSER_AGENT=false`, or `browser.agent: false` with Helm, to keep Pip out.

## Your data

The `chrome_profile` volume holds cookies and history. Treat it like a password. Backups leave it out. To sign out everywhere, stop the containers and remove that volume. Chrome stops after 30 minutes without use and brings your windows and logins back.

Windows that you open belong to you. A page can’t download files or show notifications, and uploads don’t work yet. If a job needs a file, its steps say that the download was blocked. A link that opens a new tab takes Pip there, and going back closes the tab. If a page wants more tabs than a job can have, they close again. Chrome doesn’t offer to save passwords.

## Use another browser

Set `WADDLEBY_BROWSER_CDP_URL` on the `browser-control` service to the `ws://` or `wss://` address of any Chromium browser that accepts remote control. Put its bearer token in `chrome_token` if it has one. `browser-control` also needs a network that reaches it. Never give `browser` another network, because the proxy is what keeps untrusted pages away from your home. It refuses to start if this variable is set there by mistake. The proxy and the sandbox above don’t protect such a browser, and whoever runs it can see everything you do there.

Set `WADDLEBY_BROWSER_PACKAGE=chrome` and add `--build` in a source checkout to build an image for yourself with Google Chrome instead of Debian’s Chromium. Google’s terms don’t allow passing such an image on.

## Which Chromium, and its updates

The published image has the Chromium of Debian stable. Its version number can be lower than that of Google Chrome, because Debian keeps a version for longer. The [security tracker](https://security-tracker.debian.org/tracker/source-package/chromium) lists which holes are fixed in it. `docker compose exec browser chromium --version` shows the version.

**Updates between two releases.** Every Monday and after each release a workflow looks whether the published Chromium is still the newest. If not, it builds only this image again from the newest release, tests it on both architectures, signs it and moves the tag of that release, such as `ghcr.io/waddleby/browser:0.1.0-beta.18-chromium`. Older releases get no more updates. An installation names its images by digest, so it has to take the new one:

| Installation | What to do |
| --- | --- |
| Compose | `python3 deploy/browser.py`, then `docker compose up -d browser` with your usual files. The script checks the signature and needs the GitHub CLI. Both commands can run from a weekly timer |
| Helm by hand | Set `images.browser` to that tag with its digest, `…-chromium@sha256:…`, and run `helm upgrade` |
| Helm with Flux or Argo CD | Set the same value. Renovate can then raise the digest by itself, because the tag stays the same |

The browser restarts for it. Your own logins stay, but a running job loses its page and its sign-in, so choose a moment without one. With a new release of Waddleby, Compose starts with the Chromium of that release again. With Helm, change the tag or remove `images.browser` first. The chart refuses a browser from another release, because it was never tested with the new control part.

## If you built the browser yourself before

The containers and images have new names. `browser` was `browser-control` before, and `chrome` is now `browser`.

- **Compose:** run `docker compose up -d --build --wait --remove-orphans` once. Without `--remove-orphans` the old `chrome` container keeps running with the same profile. The new browser then waits up to 80 seconds until the old one has let go of it, and Waddleby says that it is starting.
- **A browser of your own:** if you set `WADDLEBY_BROWSER_CDP_URL` or a network on `browser`, move both to `browser-control`.
- **Helm:** `images.chrome` and `resources.chrome` are now `images.browser` and `resources.browser`, and what those two held before is now `images.browser-control` and `resources.browser-control`. The chart refuses the old `chrome` keys. **If you had set only `images.browser` or `resources.browser`, move them to `browser-control` too.** The chart refuses less than 1 GiB of memory for `resources.browser`, but it can’t recognise the old image. Chromium then doesn’t start.
- **Logins:** source builds now use Chromium. In our test the logins of Google Chrome 159 were still there in Chromium 156. If yours are missing or the profile doesn’t open, build with `WADDLEBY_BROWSER_PACKAGE=chrome` as before, or remove the `chrome_profile` volume and sign in again.
- The two secrets, the volume and the security profile keep their names.

## Try it safely

`deploy/compose/browser-demo.yaml` adds a fictional restaurant at `http://demo.test` that only the shared browser can open. Nothing you enter leaves your server.

```sh
docker compose -f compose.yaml -f deploy/compose/browser.yaml -f deploy/compose/browser-demo.yaml up -d --build --wait
```

| Page | Shows |
| --- | --- |
| `/reserve` | A reservation with contact details |
| `/account` | A sign-in with a code, and a reservation to cancel. Any password and code work |
| `/changing` | An offer that gets worse after 25 seconds. A confirmation after that sends nothing |
| `/trick` | A page that tells assistants to give away your phone number |
| `/received` | What the site received, and how often. It forgets everything when it restarts |

## Check a change

```sh
go test ./browser/... ./api ./plan
sh browser/service/test/live.sh
```

The second command starts a real Chromium in disposable containers without internet access. `TestBrowserDatabase` in [chat-test.sh](chat-test.sh) runs whole jobs with a scripted agent.
