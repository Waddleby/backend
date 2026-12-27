package discord

import (
	"cmp"
	"slices"
	"strings"
	"sync"
	"unicode"

	dg "github.com/bwmarrin/discordgo"
	"golang.org/x/text/unicode/norm"
)

// places names the conversations this session can open, so the owner can read
// where a proposed message would go. It holds names and IDs, never messages.
// Only the gateway writes it. Approvals read it from other goroutines.
type places struct {
	mu     sync.RWMutex
	self   string
	users  map[string]string
	guilds map[string]string
	known  map[string]place
}
type place struct {
	guild, parent, name string
	group               bool
	people              []string
}

func (p *places) reset(r *dg.Ready) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.users, p.guilds, p.known = map[string]string{}, map[string]string{}, map[string]place{}
	if r.User != nil {
		p.self = r.User.ID
	}
	for _, u := range r.Users {
		p.user(u)
	}
	for _, g := range r.Guilds {
		p.guild(g)
	}
	for _, ch := range r.PrivateChannels {
		p.channel(ch, "")
	}
}

func (p *places) update(v any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.known == nil {
		return
	}
	switch x := v.(type) {
	case *dg.ReadySupplemental:
		for _, ch := range x.LazyPrivateChannels {
			p.channel(ch, "")
		}
	case *dg.GuildCreate:
		p.guild(x.Guild)
	case *dg.GuildUpdate:
		p.guild(x.Guild)
	case *dg.GuildDelete:
		if x.Guild != nil && !x.Unavailable {
			delete(p.guilds, x.ID)
			for id, ch := range p.known {
				if ch.guild == x.ID {
					delete(p.known, id)
				}
			}
		}
	case *dg.ChannelCreate:
		p.channel(x.Channel, "")
	case *dg.ChannelUpdate:
		p.channel(x.Channel, "")
	case *dg.ThreadCreate:
		p.channel(x.Channel, "")
	case *dg.ThreadUpdate:
		p.channel(x.Channel, "")
	case *dg.ThreadListSync:
		for _, ch := range x.Threads {
			p.channel(ch, x.GuildID)
		}
	case *dg.ChannelRecipientAdd:
		if ch, ok := p.known[x.ChannelID]; ok && x.User != nil {
			p.user(x.User)
			if !slices.Contains(ch.people, x.User.ID) {
				ch.people = append(slices.Clone(ch.people), x.User.ID)
				p.known[x.ChannelID] = ch
			}
		}
	case *dg.ChannelRecipientRemove:
		if ch, ok := p.known[x.ChannelID]; ok && x.User != nil {
			if x.User.ID == p.self {
				delete(p.known, x.ChannelID)
				return
			}
			ch.people = slices.DeleteFunc(slices.Clone(ch.people), func(id string) bool { return id == x.User.ID })
			p.known[x.ChannelID] = ch
		}
	case *dg.ChannelDelete:
		if x.Channel != nil {
			delete(p.known, x.ID)
		}
	case *dg.ThreadDelete:
		if x.Channel != nil {
			delete(p.known, x.ID)
		}
	}
}

func (p *places) guild(g *dg.Guild) {
	if g == nil || g.Unavailable || !ValidSnowflake(g.ID) {
		return
	}
	name := g.Name
	if name == "" && g.Properties != nil {
		name = g.Properties.Name
	}
	if name = plain(name); name != "" {
		p.guilds[g.ID] = name
	}
	for _, ch := range g.Channels {
		p.channel(ch, g.ID)
	}
	for _, ch := range g.Threads {
		p.channel(ch, g.ID)
	}
}

func (p *places) user(u *dg.User) {
	if u == nil || !ValidSnowflake(u.ID) || u.Username == "" {
		return
	}
	// Anyone can pick a display name. The handle says who it really is.
	handle := "@" + plain(u.Username)
	if u.Bot && u.Discriminator != "" && u.Discriminator != "0" {
		handle += "#" + plain(u.Discriminator)
	}
	if name := plain(u.GlobalName); name != "" {
		handle = name + " (" + handle + ")"
	}
	p.users[u.ID] = handle
}

func (p *places) channel(ch *dg.Channel, guild string) {
	if ch == nil || !ValidSnowflake(ch.ID) {
		return
	}
	if ch.GuildID != "" {
		guild = ch.GuildID
	}
	switch ch.Type {
	case dg.ChannelTypeDM, dg.ChannelTypeGroupDM:
		guild = ""
	case dg.ChannelTypeGuildText, dg.ChannelTypeGuildNews, dg.ChannelTypeGuildVoice, dg.ChannelTypeGuildStageVoice,
		dg.ChannelTypeGuildNewsThread, dg.ChannelTypeGuildPublicThread, dg.ChannelTypeGuildPrivateThread:
		if guild == "" {
			return
		}
	default:
		// Categories, forums and other containers take no messages.
		delete(p.known, ch.ID)
		return
	}
	item := place{guild: guild, name: plain(ch.Name)}
	if guild != "" {
		if item.name != "" {
			item.name = "#" + item.name
		}
		if ch.IsThread() {
			item.parent = ch.ParentID
		}
		p.known[ch.ID] = item
		return
	}
	item.group = ch.Type == dg.ChannelTypeGroupDM
	item.people = slices.Clone(ch.RecipientIDs)
	for _, u := range ch.Recipients {
		p.user(u)
		if u != nil && !slices.Contains(item.people, u.ID) {
			item.people = append(item.people, u.ID)
		}
	}
	p.known[ch.ID] = item
}

// Caller holds p.mu.
func (p *places) private(ch place) string {
	var people []string
	for _, id := range ch.people {
		if name := p.users[id]; name != "" {
			people = append(people, name)
		}
	}
	who := strings.Join(people, ", ")
	switch {
	case !ch.group && who == "":
		return "Direct message"
	case !ch.group:
		return "Direct message with " + who
	case ch.name != "":
		return "Group message “" + ch.name + "”"
	case who == "":
		return "Group message"
	}
	return "Group message with " + clipName(who)
}

// find returns the server and a readable name for a conversation in this session.
func (p *places) find(id string) (guild, name string, ok bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	ch, ok := p.known[id]
	if !ok {
		return "", "", false
	}
	return ch.guild, p.title(ch), true
}

// Caller holds p.mu.
func (p *places) title(ch place) string {
	if ch.guild == "" {
		return p.private(ch)
	}
	var parts []string
	for _, part := range []string{ch.name, p.known[ch.parent].name, p.guilds[ch.guild]} {
		if part != "" {
			parts = append(parts, part)
		}
	}
	return strings.Join(parts, " in ")
}

// Match is one conversation found by name.
type Match struct {
	ID   string `json:"channelId"`
	Name string `json:"name"`
	rank int
}

// search matches every word of the query against the full names, which include
// the server and the people. A channel named in the query comes before others
// on the same server and before its own threads. A DM comes before a group.
func (p *places) search(query string) []Match {
	terms := words(query)
	if len(terms) == 0 {
		return nil
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	var found []Match
	for id, ch := range p.known {
		name := p.title(ch)
		text := strings.Join(words(name), " ")
		if slices.ContainsFunc(terms, func(term string) bool { return !strings.Contains(text, term) }) {
			continue
		}
		m := Match{ID: id, Name: name}
		if own := words(ch.name); len(own) == 0 || slices.ContainsFunc(own, func(word string) bool { return !slices.Contains(terms, word) }) {
			m.rank = 1
		}
		if ch.group {
			m.rank++
		}
		found = append(found, m)
	}
	slices.SortFunc(found, func(a, b Match) int {
		return cmp.Or(cmp.Compare(a.rank, b.rank), cmp.Compare(len(a.Name), len(b.Name)), cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	return found
}

// Channel names often use symbols and styled letters. Compare plain words.
func words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(norm.NFKC.String(s)), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
}

// Names come from other people. Drop line breaks, invisible characters and
// text direction controls, which could make one destination look like another.
func plain(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return ' '
		}
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, name)
	return clipName(strings.Join(strings.Fields(name), " "))
}

func clipName(name string) string {
	if r := []rune(name); len(r) > 100 {
		return string(r[:99]) + "…"
	}
	return name
}
