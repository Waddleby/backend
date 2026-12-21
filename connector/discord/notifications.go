package discord

import (
	"slices"
	"time"

	dg "github.com/bwmarrin/discordgo"
)

// Gateway dispatch is ordered. Keep only the owner's notification state,
// channel ancestry and IDs of recent matching messages, never a chat cache.
type notifications struct {
	user          string
	defaults      map[string]dg.NotificationLevel
	prefs         map[string]*dg.UserGuildSettings
	parents       map[string]string
	roles         map[string][]string
	blocked, spam map[string]bool
	matched       map[string]bool
	recent        [2048]string
	cursor        int
}

func preferences(user string, r *dg.Ready) *notifications {
	n := &notifications{user: user, defaults: map[string]dg.NotificationLevel{}, prefs: map[string]*dg.UserGuildSettings{}, parents: map[string]string{}, roles: map[string][]string{}, blocked: map[string]bool{}, spam: map[string]bool{}, matched: map[string]bool{}}
	for i, g := range r.Guilds {
		n.guild(g)
		if g != nil && i < len(r.MergedMembers) {
			n.members(g.ID, r.MergedMembers[i])
		}
	}
	if r.UserGuildSettings != nil {
		for _, p := range r.UserGuildSettings.Entries {
			n.settings(p)
		}
	}
	for _, ch := range r.PrivateChannels {
		n.channel(ch)
	}
	for _, rel := range r.Relationships {
		n.relationship(rel)
	}
	return n
}
func (n *notifications) members(id string, members []*dg.Member) {
	for _, m := range members {
		if m != nil && (m.UserID == n.user || m.User != nil && m.User.ID == n.user) {
			n.roles[id] = slices.Clone(m.Roles)
			return
		}
	}
}
func (n *notifications) guild(g *dg.Guild) {
	if g == nil || g.Unavailable || !ValidSnowflake(g.ID) {
		return
	}
	n.defaults[g.ID] = dg.NotificationLevel(g.DefaultMessageNotifications)
	n.members(g.ID, g.Members)
	for _, ch := range g.Channels {
		n.channel(ch)
	}
	for _, ch := range g.Threads {
		n.channel(ch)
	}
}
func (n *notifications) channel(ch *dg.Channel) {
	if ch == nil {
		return
	}
	n.parents[ch.ID] = ch.ParentID
	if ch.IsSpam {
		n.spam[ch.ID] = true
	} else {
		delete(n.spam, ch.ID)
	}
}
func (n *notifications) relationship(r *dg.Relationship) {
	if r == nil {
		return
	}
	if r.Type == dg.RelationshipBlocked || r.IsSpamRequest {
		n.blocked[r.ID] = true
	} else {
		delete(n.blocked, r.ID)
	}
}
func (n *notifications) settings(p *dg.UserGuildSettings) {
	if p == nil {
		return
	}
	if old := n.prefs[p.GuildID]; old != nil && p.Version != 0 && old.Version > p.Version {
		return
	}
	n.prefs[p.GuildID] = p
}

func (n *notifications) update(v any) {
	switch x := v.(type) {
	case *dg.UserGuildSettingsUpdate:
		n.settings(x.UserGuildSettings)
	case *dg.ReadySupplemental:
		for i, g := range x.Guilds {
			if g != nil && i < len(x.MergedMembers) {
				n.members(g.ID, x.MergedMembers[i])
			}
		}
		for _, ch := range x.LazyPrivateChannels {
			n.channel(ch)
		}
	case *dg.GuildCreate:
		n.guild(x.Guild)
	case *dg.GuildUpdate:
		n.guild(x.Guild)
	case *dg.GuildDelete:
		if x.Guild != nil {
			delete(n.defaults, x.ID)
			delete(n.roles, x.ID)
		}
	case *dg.GuildMemberUpdate:
		if x.Member != nil {
			n.members(x.GuildID, []*dg.Member{x.Member})
		}
	case *dg.ChannelCreate:
		n.channel(x.Channel)
	case *dg.ChannelUpdate:
		n.channel(x.Channel)
	case *dg.ThreadCreate:
		n.channel(x.Channel)
	case *dg.ThreadUpdate:
		n.channel(x.Channel)
	case *dg.ThreadListSync:
		for _, ch := range x.Threads {
			n.channel(ch)
		}
	case *dg.RelationshipAdd:
		n.relationship(x.Relationship)
	case *dg.RelationshipUpdate:
		n.relationship(x.Relationship)
	case *dg.RelationshipRemove:
		if x.Relationship != nil {
			delete(n.blocked, x.ID)
		}
	}
}

func muted(active bool, cfg *dg.MuteConfig, now time.Time) bool {
	return active && (cfg == nil || cfg.EndTime == nil || cfg.EndTime.After(now))
}

// Match notification eligibility, not whether a particular phone happened
// to display a push. Parent overrides apply before the more specific ones.
func (n *notifications) matches(m *dg.Message, now time.Time) bool {
	if m == nil || m.Author == nil || m.Author.ID == n.user || n.blocked[m.Author.ID] || n.spam[m.ChannelID] || m.Flags&dg.MessageFlagsSuppressNotifications != 0 {
		return false
	}
	level, known := n.defaults[m.GuildID]
	if m.GuildID == "" {
		level = dg.NotificationLevelAllMessages
	} else if !known {
		return false
	}
	p := n.prefs[m.GuildID]
	if p != nil {
		if muted(p.Muted, p.MuteConfig, now) {
			return false
		}
		if p.MessageNotifications != dg.NotificationLevelInherit {
			level = p.MessageNotifications
		}
		parent := n.parents[m.ChannelID]
		for _, id := range []string{n.parents[parent], parent, m.ChannelID} {
			if id == "" {
				continue
			}
			for _, override := range p.ChannelOverrides {
				if override == nil || override.ChannelID != id {
					continue
				}
				if muted(override.Muted, override.MuteConfig, now) {
					return false
				}
				if override.MessageNotifications != dg.NotificationLevelInherit {
					level = override.MessageNotifications
				}
			}
		}
	}
	switch level {
	case dg.NotificationLevelAllMessages:
		return true
	case dg.NotificationLevelOnlyMentions:
		if slices.ContainsFunc(m.Mentions, func(u *dg.User) bool { return u != nil && u.ID == n.user }) {
			return true
		}
		if m.MentionEveryone && (p == nil || !p.SuppressEveryone) {
			return true
		}
		return (p == nil || !p.SuppressRoles) && slices.ContainsFunc(m.MentionRoles, func(id string) bool { return slices.Contains(n.roles[m.GuildID], id) })
	}
	return false
}

func (n *notifications) remember(id string) {
	if n.matched[id] {
		return
	}
	delete(n.matched, n.recent[n.cursor])
	n.recent[n.cursor] = id
	n.cursor = (n.cursor + 1) % len(n.recent)
	n.matched[id] = true
}
