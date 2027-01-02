# 24 · Apps, keys and models on the settings page

**Decided on 2 January 2027.** The owner sets up apps, keys and models in the web app. Each service keeps its own keys, and none of them comes back to the browser.

## The problem

Setting up Waddleby meant about 40 variables, several key files and a restart for each change. Names such as `WADDLEBY_MODELS_LARK_EFFORT` said nothing to an owner. A variable also holds one value, so there was one Slack app, one place for events from Google and one provider for calls.

## Decision

The owner sets these things in the web app under **Settings → Server**. Variables remain for what the containers need to start and to find each other.

- **Each service keeps its own.** The gateway keeps apps and the provider of the quick check, chat keeps calls and push, the agent keeps models, and PostgreSQL keeps the switches for background work. There is no common store of keys, and no service can read those of another one.
- **The server describes the forms.** The web app draws fields it gets and knows none of them, like it already does for connectors.
- **Secrets go in and never come out.** The page learns only that one is saved. A changed address needs its key again, so nobody with an open session can send a saved key to a server of their own.
- **Only an owner session may change them.** Paired devices cannot.
- **Changes apply at once.** Listeners restart with the new app. A running reply or call ends with the settings it started with.
- **Old variables are taken over once.** After that the page decides. What the owner removes does not come back with the next start.

The quick check of updates runs in the gateway instead of a container of its own. It needed a second place for a key and only made one request at a time.

## Consequences

The keys lie in private volumes without encryption of their own, like the keys of connected accounts before. Whoever can read the volumes can read them, and a backup holds them. The model provider's key for the quick check is now in the same process as the accounts, which already holds keys that reach further.

An installation cannot be described completely by its Compose file anymore. The volumes belong to the backup.
