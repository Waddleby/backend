package discord

import (
	"encoding/json/v2"
	"fmt"
	"strings"

	"waddleby.local/waddleby/connector"
)

// Form describes local configuration only. Session material is never a field.
func Form() connector.Form {
	return connector.Form{
		Version: 1, Name: "Discord", Symbol: "bubble.left.and.bubble.right", Icon: "discord", Kind: "connector", Authorization: "login",
		Description: "Sign in with a QR code to follow Discord notifications without polling. Sending is off by default.",
		Warning:     Warning,
		Fields: []connector.Field{
			{Key: "acknowledge", Type: "toggle", Required: true, Label: "I understand the risk to my Discord account"},
			connector.AccountLabel(),
			{Key: "events", Type: "toggle", DefaultOn: true, Label: "Follow Discord notifications", Hint: "Monitor direct messages and server messages that match your Discord settings. Muted conversations stay quiet."},
			{Key: "channels", Type: "list", Advanced: true, Label: "Limit monitoring to conversations", Placeholder: "Channel links or DM IDs, separated by commas", Hint: "Optional. Leave blank to follow Discord. Enter a thread’s own link to include it."},
			{Key: "publish", Advanced: true, Type: "toggle", Label: "Let Pip list selected conversations", Hint: "Shares selected channel IDs with Pip on request. Message history is excluded."},
			{Key: "sendTo", Advanced: true, Type: "list", Label: "Where Pip can propose messages", Placeholder: "Channel links or DM IDs", Hint: "Optional. Leave blank to block sending. If monitoring is limited, use only those conversations. You must approve every send."},
		},
	}
}

type Preferences struct {
	Channels    []string `json:"channels"`
	Events      bool     `json:"events"`
	Publish     bool     `json:"publish"`
	SendTo      []string `json:"sendTo"`
	Acknowledge bool     `json:"acknowledge"`
}

func parseChannel(raw string) (Channel, bool) {
	path := strings.TrimPrefix(strings.TrimSpace(raw), "https://discord.com/channels/")
	guild, id, hasGuild := strings.Cut(path, "/")
	if !hasGuild {
		guild, id = "", path
	} else if guild == "@me" {
		guild = ""
	} else if !ValidSnowflake(guild) {
		return Channel{}, false
	}
	return Channel{GuildID: guild, ID: id}, ValidSnowflake(id)
}

// The same validation runs on save and again when binding a verified identity.
func PreferencesFor(values map[string]any) (Preferences, []Channel, error) {
	data, err := json.Marshal(values)
	p := Preferences{Events: true}
	if err != nil || json.Unmarshal(data, &p, json.RejectUnknownMembers(true)) != nil || !p.Acknowledge || len(p.Channels) > 100 || len(p.SendTo) > 100 {
		return p, nil, ErrConfig
	}
	var channels []Channel
	index := make(map[string]int)
	for _, raw := range p.Channels {
		ch, ok := parseChannel(raw)
		if _, seen := index[ch.ID]; !ok || seen {
			return p, nil, ErrConfig
		}
		index[ch.ID] = len(channels)
		channels = append(channels, ch)
	}
	for _, raw := range p.SendTo {
		ch, ok := parseChannel(raw)
		i, found := index[ch.ID]
		if ok && !found && len(p.Channels) == 0 {
			i = len(channels)
			index[ch.ID] = i
			channels = append(channels, ch)
			found = true
		}
		if !ok || !found || channels[i].GuildID != ch.GuildID || channels[i].AllowSend {
			return p, nil, ErrConfig
		}
		channels[i].AllowSend = true
	}
	return p, channels, nil
}

func (p Preferences) Summary() string {
	parts := []string{"Monitoring off"}
	if p.Events {
		if len(p.Channels) == 0 {
			parts[0] = "DMs and Discord notifications"
		} else {
			parts[0] = fmt.Sprintf("%d selected", len(p.Channels))
		}
	}
	if p.Publish {
		parts = append(parts, "Channel list shared on request")
	}
	if len(p.SendTo) == 0 {
		parts = append(parts, "Sending blocked")
	} else {
		parts = append(parts, fmt.Sprintf("Approval required in %d", len(p.SendTo)))
	}
	return strings.Join(parts, " · ")
}

// Draft binds a proposed plain-text send to a selected destination. Only the
// owner's subsequent one-use approval can release it.
func Draft(a connector.Account, raw string) (connector.Write, error) {
	var request struct {
		Channel string `json:"channelId"`
		Text    string `json:"text"`
	}
	if json.Unmarshal([]byte(raw), &request, json.RejectUnknownMembers(true)) != nil || !ValidSnowflake(request.Channel) || !validBody(request.Text) {
		return connector.Write{}, ErrConfig
	}
	for _, ch := range a.Resources {
		if ch.ID == "discord:"+request.Channel && ch.Writable {
			return connector.Write{Operation: send, Destination: ch.ID, Version: ch.Version, Body: request.Text}, nil
		}
	}
	return connector.Write{}, ErrConfig
}

const ListTool = "list_selected_channels"
const SendTool = "send_message"

type Tool struct {
	Name, Description, Schema, Fingerprint string
	Read                                   bool
}

func (p Preferences) Tools() []Tool {
	var tools []Tool
	add := func(name, description, schema string, read bool) {
		tools = append(tools, Tool{Name: name, Description: description, Schema: schema, Read: read, Fingerprint: digest(name, description, schema)})
	}
	if p.Publish {
		add(ListTool, "List the selected Discord channel IDs. Does not fetch messages.", `{"type":"object","properties":{},"additionalProperties":false}`, true)
	}
	if len(p.SendTo) > 0 {
		add(SendTool, "Propose one plain-text message as the owner. Each send requires review.", `{"type":"object","properties":{"channelId":{"type":"string"},"text":{"type":"string","maxLength":2000}},"required":["channelId","text"],"additionalProperties":false}`, false)
	}
	return tools
}

func PresentApproval(tool string, read bool, card *connector.ApprovalCard, values connector.ApprovalFields) {
	if tool == SendTool {
		card.Title = "Send message"
		card.Confirm = card.Title
		card.Reject = "Don’t send"
		card.Effect = "This message will be sent from your account."

		values.Show(card, "Channel", "channelId")

		values.Show(card, "Message", "text")
	}
}
