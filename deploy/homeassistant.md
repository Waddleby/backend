# Home Assistant

The gateway connects to Home Assistant's own [WebSocket API](https://developers.home-assistant.io/docs/api/websocket/). It follows live changes, reads history and runs one approved action at a time. The MCP Server integration is not needed.

## Connect

1. In Home Assistant, create a separate user without administrator rights and sign in as that user. Create a long-lived access token under **Profile → Security**.
2. Add `homeassistant` to `--apps` and follow the [gateway setup](web.md#deploy-connectors). On Kubernetes, set [`connectors.homeassistant`](helm/waddleby/README.md#optional-integrations).
3. In **Settings → Connectors**, enter the address you open in your browser and the token.
4. Choose devices. **View** shares the state, live changes and history. **Control** also lets Pip propose actions.

Nothing is shared until step 4. One installation connects one home, because watches and history belong to a single house. A new address counts as another house and starts without shared devices. A replaced token keeps the choice.

## What is enforced where

- **The gateway holds the token and the choice.** It subscribes to the chosen devices by exact ID and checks every reading, history request and action against the list. The list of all devices only goes to the signed-in owner's settings page.
- **The worker receives the chosen devices without any write operation.** It has no path to run an action.
- **Every action needs its own approval.** It names one device, one action of that device's own domain and its parameters. Scripts, templates, areas and a second target are refused. The gateway checks the device again before sending. If its state differs from what the approval showed, nothing runs. A lost answer is reported as unconfirmed and never sent again.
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

It switches a demo light. Never point it at a real home.
