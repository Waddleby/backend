# Edit the assistant profile on the server

The [content volume](content.md) holds published files. The database selects the current revisions. The Markdown tool uses the same authenticated v1 API as the apps and connects only to the host’s loopback address. The Caddy profile keeps this internal listener off the host. These operator commands require a separate maintenance configuration with a host-only listener. Do not publish the internal port to the LAN or internet. Set WADDLEBY_PORT if the deployment uses a nondefault port.

```sh
profile=$(python3 deploy/profiles.py pull)
cat "$profile/README.md"
${EDITOR:-vi} "$profile/SOUL.md"
python3 deploy/profiles.py apply "$profile/SOUL.md"
```

Pull creates a new private checkout under `private/profiles/`. For a project use `python3 deploy/profiles.py pull --topic TOPIC_UUID`. A project checkout contains that notebook alone. It inherits the project area. A file is a whole note of up to 1,024 UTF-8 bytes. Each notebook accepts up to 32 notes within 8 KiB of serialized text.

| File | Meaning |
| --- | --- |
| IDENTITY.md | Name and color on separate labeled lines, then a blank line and the assistant’s role. Global only. Complete first launch in the app before editing. |
| SOUL.md | Voice, personality and conversational initiative |
| USER.md | Background the owner wants available in this conversation |
| MEMORY.md | Curated facts and decisions in this conversation |
| AGENTS.md | Standing conventions for working together |
| notes/ | Other owner notes by category and ID, including additional profile entries and area-specific global notes |
| review/ and skills/ | Read-only snapshots. Use the app for review, consent and skill edits. |

In IDENTITY.md, apply name and color separately from changes to the role. The two edits use separate revision checks. Use Forget in the app to remove the role.

The newest eligible owner entry in each section gets the short filename. Empty templates create an entry when applied. The Markdown filename does not confer authority. Editing a file has no effect until apply succeeds. Use one writer per checkout. If another client changes the notebook, pull a new copy and compare the text. After an interrupted write, check the current note before trying again.

Use `python3 deploy/profiles.py undo "$profile/SOUL.md"` to restore the prior text from that checkout, or to forget a newly added entry. This creates another version. It cannot restore dependent records, history cutoffs, canceled jobs or decisions. Blank text and file deletion do not change the server. Use Forget in the app for intentional removal.

**Private copies.** The files and local undo history contain plaintext. Keep them off shared drives and out of source control. The app cannot erase entries in downloaded checkouts or backups. Remove obsolete checkouts, including hidden history, when finished. Never mount this directory into the agent.
