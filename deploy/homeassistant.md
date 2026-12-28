# Home Assistant

The gateway connects to Home Assistant's own [WebSocket API](https://developers.home-assistant.io/docs/api/websocket/). It follows live changes, reads history and runs one approved action at a time. The MCP Server integration is not needed.

## Connect

1. In Home Assistant, create a separate user without administrator rights and sign in as that user. Create a long-lived access token under **Profile → Security**.
2. Add `homeassistant` to `--apps` and follow the [gateway setup](web.md#deploy-connectors). On Kubernetes, set [`connectors.homeassistant`](helm/waddleby/README.md#optional-integrations).
3. In **Settings → Connectors**, enter the address you open in your browser and the token.
4. Choose devices. **View** shares the state, live changes and history. **Control** also lets Pip propose actions.

Nothing is shared until step 4. One installation connects one home, because watches and history belong to a single house. A new address counts as another house and starts without shared devices. A replaced token keeps the choice.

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

- **Scheduled tasks need their own consent.** **Let scheduled tasks use allowed reads** does not cover these features, even if it was on before. Choose **Let scheduled tasks read these too** next to them. A feature you turn on later is not included until you choose it again.
- **Automation runs show no states of other devices.** A step’s state, its expected state or an error message appears only if the step names nothing but shared devices, without a template, area or other script. A step aimed at an area, floor, label or device does not count as such. Whatever a template filled in is left out.
- **Automation runs can still hint at other devices.** Whether a step passed is shown, and so are names and texts you wrote into the automation. A step called “Only if the alarm is on” that passed says something about the alarm. Share an automation only if that is fine.
- **What can still slip through.** Logs, repairs and release notes are free text. The gateway removes the IDs of devices that are not shared and whatever looks like a password, token, key or email address. It cannot recognize a name, a place or a secret in an unusual form. The text goes to the configured model.
- **Repairs are not fixed from here.** A fix runs steps that only its integration knows, so an approval could not show what would happen.
- **Updates ask for a backup** if the update offers one. The approval shows both versions, the release summary and whether there is a backup. Home Assistant Core and its operating system install exactly the version shown. Apps, the Supervisor and many devices do not accept a version. Home Assistant then installs whatever is newest at that moment, and the approval says so. A long installation is reported as started. If it ends without a new version, Pip says that too. `control_device` cannot install updates. A button of the class `update` that you set to **Control** still can, so its approval warns about it.
- **The full log file, templates, raw actions and dashboards** are not available.

## What is enforced where

- **The gateway holds the token and the choice.** It subscribes to the chosen devices by exact ID and checks every reading, history request and action against the list. The list of all devices only goes to the signed-in owner's settings page.
- **The worker receives the chosen devices without any write operation.** It has no path to run an action.
- **Every action needs its own approval.** It names one device, one action of that device's own domain and its parameters. Templates, areas and a second target are refused. A script or automation the owner sets to **Control** can be run, with everything it does. The gateway checks the device again before sending. If its state differs from what the approval showed, nothing runs. A lost answer is reported as unconfirmed and never sent again.
- **An approval names everything that is not shared.** Those entries come first, with their number. Only shared ones are shortened. What Pip learns after a decision has no IDs of other devices.
- **A refused token is used once.** Home Assistant can block an address after repeated failed logins, so the gateway waits for a new token.
- **A refused plain request can delay an alarm about a silent sensor.** The time of a sensor's last report needs a request outside the live connection. If a proxy refuses it, the gateway tries again after 15 minutes, so each refusal can delay such an alarm by up to that long.
- **A feature that is off has no tool.** The gateway cannot list, inspect or run it, and turning it off ends its open approvals. Before a change it reads the home again and compares everything the approval showed. Afterwards it checks the result.
- **Removing a device, its control or the account** ends the session, open approvals and waiting changes for it.

A Home Assistant user without administrator rights can still see every entity. The choice in Waddleby is what limits Pip.

## Live changes and gaps

Ordinary changes are grouped for about a minute and sensor readings for up to six hours, with their lowest and highest values. Smoke, gas, carbon monoxide, moisture, tamper and safety sensors, sirens and triggered alarms go out at once. Diagnostic entities such as signal strength never wake Pip on their own.

After a disconnect or restart, the gateway reads the history since the last delivered change, up to 24 hours back. Watches continue across a gap that history covers completely. If the recorder excludes a device or the gap is longer, watches start again and Activity shows the gap.

This is not a safety system. Keep safety-critical automations and alarms in Home Assistant.

## Test

`go test ./connector/home ./gateway` uses a fictional home. To check a real version, start a disposable Home Assistant with `default_config:` and `demo:`, create a token for a user without administrator rights and run:

```sh
WADDLEBY_TEST_HA_URL=http://127.0.0.1:8123 WADDLEBY_TEST_HA_TOKEN=… go test ./connector/home -run TestLive -v
```

Add `WADDLEBY_TEST_HA_ADMIN_TOKEN` with the token of an administrator to test the optional features too. They also need an automation with the ID `evening_light` that ran at least once.

The tests switch a demo light, create and delete an area and install demo updates. Never point them at a real home.
