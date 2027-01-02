# Home Assistant

The gateway connects to Home Assistant's own [WebSocket API](https://developers.home-assistant.io/docs/api/websocket/). It follows live changes, reads history and runs one approved action at a time. The MCP Server integration is not needed.

## Connect

1. In Home Assistant, create a separate user without administrator rights and sign in as that user. Create a long-lived access token under **Profile → Security**.
2. Open **Settings → Connectors**, choose Home Assistant and enter the address and the token. On Kubernetes, a private address also needs [`network.homeAssistant.cidr`](helm/waddleby/README.md#optional-integrations).
3. In **Settings → Connectors**, enter the address you open in your browser and the token.
4. Leave out what Pip should not see. As soon as you connect, Pip sees **all devices** and can propose actions, also for those you add later. That includes cameras, locks, alarms and who is at home.

One installation connects one home, because watches and history belong to a single house. A new address counts as another house and starts without shared devices. A replaced token keeps the choice.

## All devices or only some

| | Shared | New devices |
| --- | --- | --- |
| **All devices** | Everything except the rooms and devices you leave out. Default for new connections | Shared, unless they may belong to something you left out |
| **Only selected devices** | Exactly the entities you pick | Not shared |

**View** shares the state, live changes and history. **Control** also lets Pip propose actions, each with its own approval. In both modes you can limit something to **View**, and hiding it always takes away control too.

**Connections from before keep their choice.** An upgrade shares nothing new, even if you never picked a device. To switch, open **Settings → Connectors → Home Assistant**, choose **All devices**, check the list and save. Your earlier picks stay stored in case you switch back.

What you leave out stays out. Home Assistant can rename, move or replace things, so one rule covers the rest: **whatever is not certain to be outside everything you left out stays hidden until you look at it.** Settings then says **Review devices**.

- **A device** covers all of its entities, now and later, its parts, and the same hardware in another integration. Renaming an entity or adding the device again changes nothing.
- **A replaced device.** Once something you left out is gone from Home Assistant, new devices stay hidden until you decide, because one of them can be the replacement. The same goes for whatever takes over an entity ID.
- **A room** covers all of the hardware that has any of its entries in the room, including parts with a room of their own, and single entities you put there. If you move a device out of the room, it is shared.
- **A new device without a room** stays hidden while a room is left out, until it gets a room or you decide.
- **A deleted room** leaves nothing that tells what was inside. What was in it, and everything without a room, stays hidden until you decide.
- **An entity without a device**, such as a helper or script, is recognized by its registry entry. Some entities defined in YAML have no unique ID and therefore no entry. They are only known by their entity ID, so a renamed one counts as new.
- **Groups, scenes, scripts, automations and templates** can show or change devices that you left out. Leave them out as well if that matters. The approval for a scene, script, automation or old-style group says so.

While Home Assistant changes its registry in a way that could affect an exception, the gateway shares nothing until it has read the registry again, usually for a second or two. A new device appears after about half a minute. If entities keep arriving, the gateway looks again every five minutes at most, without interrupting watches or requests. While something is left out, a new device can be the same hardware, so it interrupts sharing for a second or two as well.

If you go back to an older version, nothing is shared until you upgrade again or pick devices there.

## Optional features

Statistics, automation runs, logs, repairs, areas and updates are off on every new and existing account. The owner turns each one on in **Settings → Connectors → Home Assistant** under **More from Home Assistant**. **View** only reads. **Manage** also lets Pip propose changes, each with its own approval.

| Feature | View | Manage | Token |
| --- | --- | --- | --- |
| Long-term statistics | Averages, lows, highs and meter changes of shared devices | – | Any user |
| Automation runs | Steps, decisions and fixed settings of shared automations and scripts | – | Administrator |
| Logs | About 50 recent warnings and errors | – | Administrator |
| Repairs | Open and ignored issues | Ignore an issue or show it again | Any user |
| Areas and devices | All areas, with shared devices and entities | Create, rename and delete areas, rename a shared device, move it with its parts or one entity | View: any user. Manage: administrator |
| Updates | Every update, also of devices that are not shared | Install one update | View: any user, but full release notes need an administrator. Manage: administrator |

An existing token without administrator rights keeps working. Pip says that a feature needs an administrator’s token, and nothing else changes. An administrator’s token can do everything in Home Assistant, so the choices in Waddleby are then the only limit. Use a separate administrator for it, and only if you need one of these features.

- **Scheduled tasks need their own consent.** **Let scheduled tasks use allowed reads** does not cover these features, even if it was on before. Choose **Let scheduled tasks read these too** next to them. The same goes for the history of all devices, which has its own switch in **All devices**. A feature you turn on later is not included until you choose it again.
- **Automation runs show no states of other devices.** A step’s state, its expected state or an error message appears only if the step names nothing but shared devices, without a template, area or other script. A step aimed at an area, floor, label or device does not count as such. Whatever a template filled in is left out.
- **Automation runs can still hint at other devices.** Whether a step passed is shown, and so are names and texts you wrote into the automation. A step called “Only if the alarm is on” that passed says something about the alarm. Share an automation only if that is fine.
- **What can still slip through.** Logs, repairs and release notes are free text. The gateway removes the IDs of devices that are not shared and whatever looks like a password, token, key or email address. It cannot recognize a name, a place or a secret in an unusual form. The text goes to the configured model.
- **Repairs are not fixed from here.** A fix runs steps that only its integration knows, so an approval could not show what would happen.
- **Updates ask for a backup** if the update offers one. The approval shows both versions, the release summary and whether there is a backup. Home Assistant Core and its operating system install exactly the version shown. Apps, the Supervisor and many devices do not accept a version. Home Assistant then installs whatever is newest at that moment, and the approval says so. A long installation is reported as started. If it ends without a new version, Pip says that too. `control_device` cannot install updates. A button of the class `update` with **Control** still can, so its approval warns about it.
- **The full log file, templates, raw actions and dashboards** are not available.

## What is enforced where

- **The gateway holds the token and the choice.** It checks every reading, history request and action against exact entity IDs. With **All devices** it follows the whole home and drops what you left out before anything else sees it. It works out the exact IDs from Home Assistant's registry and shares nothing while it cannot read that. The list of all devices only goes to the signed-in owner's settings page.
- **The worker receives the shared devices without any write operation.** It has no path to run an action.
- **Every action needs its own approval.** It names one device, one action of that device's own domain and its parameters. Templates, areas and a second target are refused. A script or automation with **Control** can be run, with everything it does. The gateway checks the device again before sending. If its state differs from what the approval showed, nothing runs. A lost answer is reported as unconfirmed and never sent again.
- **An approval names everything that is not shared.** Those entries come first, with their number. Only shared ones are shortened. What Pip learns after a decision has no IDs of other devices.
- **A refused token is used once.** Home Assistant can block an address after repeated failed logins, so the gateway waits for a new token.
- **A refused plain request can delay an alarm about a silent sensor.** The time of a sensor's last report needs a request outside the live connection. If a proxy refuses it, the gateway tries again after 15 minutes, so each refusal can delay such an alarm by up to that long.
- **A feature that is off has no tool.** The gateway cannot list, inspect or run it, and turning it off ends its open approvals. Before a change it reads the home again and compares everything the approval showed. Afterwards it checks the result.
- **Removing a device, its control or the account** ends the session, open approvals and waiting changes for it.

A Home Assistant user without administrator rights can still see every entity. The choice in Waddleby is what limits Pip.

## Live changes and gaps

Ordinary changes are grouped for about a minute and sensor readings for up to six hours, with their lowest and highest values. Smoke, gas, carbon monoxide, moisture, tamper and safety sensors, sirens and triggered alarms go out at once. Diagnostic entities such as signal strength never wake Pip on their own.

With **All devices**, only locks, covers, valves, alarms, sirens, doors, windows and hazard sensors can start a check on their own. Readings, lamps, motion, media players and updates cannot, but Pip sees them when you ask, and a watch can follow each of them. Diagnostic, configuration and hidden entities are not listed. Pip finds them by name, for example a battery.

In a home with more than 256 shared entities, Pip’s copy of the current states is up to 15 seconds old, and up to a minute for readings. Watches still react within seconds. The gateway shares at most 10,000 entities and leaves out technical ones first.

After a disconnect or restart, the gateway reads the history since the last delivered change, up to 24 hours back. With **All devices** it does this for watched devices and those that can start a check. Watches continue across a gap that history covers completely. If the recorder excludes a device or the gap is longer, watches start again and Activity shows the gap.

This is not a safety system. Keep safety-critical automations and alarms in Home Assistant.

## Test

`go test ./connector/home ./gateway` uses a fictional home. Check a new Home Assistant version by hand with a disposable installation, never with a real home.
