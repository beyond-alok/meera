package bot

import (
	"context"
	"fmt"
	"log"
	"meera-bot/queue"
	"meera-bot/youtube"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"
)

// handlePlay handles: meera play <query or URL>
func (b *Bot) handlePlay(e *events.MessageCreate, args []string) {
	if e.GuildID == nil {
		b.reply(e.ChannelID, "i can only play music inside a server channel.")
		return
	}
	guildID := *e.GuildID

	if len(args) == 0 {
		b.reply(e.ChannelID, "give me a song name or youtube link to play.")
		return
	}

	vcID, err := b.getUserVoiceChannel(guildID, e.Message.Author.ID)
	if err != nil {
		b.reply(e.ChannelID, "hop into a voice channel first so i know where to join.")
		return
	}

	query := strings.Join(args, " ")
	player := b.getOrCreatePlayer(guildID)

	statusMsg, _ := b.client.Rest.CreateMessage(e.ChannelID, discord.MessageCreate{
		Content: "searching songs for you...",
	})
	clearStatus := func() {
		if statusMsg != nil {
			_ = b.client.Rest.DeleteMessage(e.ChannelID, statusMsg.ID)
			statusMsg = nil
		}
	}
	defer clearStatus()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	if err := player.JoinChannel(ctx, vcID); err != nil {
		b.reply(e.ChannelID, fmt.Sprintf("couldn't join your voice channel: %v", err))
		return
	}

	isURL := strings.HasPrefix(query, "http://") || strings.HasPrefix(query, "https://")
	isPlaylist := isURL && (strings.Contains(query, "playlist?list=") || (strings.Contains(query, "list=") && !strings.Contains(query, "v=")))

	if isPlaylist {
		results, playlistTitle, err := youtube.GetPlaylist(b.config.YtdlpPath, query, 100)
		if err != nil {
			b.reply(e.ChannelID, fmt.Sprintf("couldn't load that playlist: %v", err))
			return
		}
		if len(results) == 0 {
			b.reply(e.ChannelID, "didn't find any playable songs in that playlist.")
			return
		}

		var playlistTracks []*queue.Track
		for _, r := range results {
			playlistTracks = append(playlistTracks, &queue.Track{
				Title:       r.Title,
				URL:         r.URL,
				Duration:    r.Duration,
				Thumbnail:   r.Thumbnail,
				RequestedBy: e.Message.Author.Username,
			})
		}

		addedCount, err := player.AddTracks(playlistTracks)
		if err != nil && addedCount == 0 {
			b.reply(e.ChannelID, fmt.Sprintf("couldn't add tracks to the queue: %v", err))
			return
		}

		title := playlistTitle
		if title == "" {
			title = "YouTube Playlist"
		}

		embed := discord.NewEmbed().
			WithTitle("Added Playlist to Queue").
			WithDescription(fmt.Sprintf("**[%s](%s)**", title, query)).
			WithColor(0x2f3136).
			WithFields(
				discord.EmbedField{Name: "Tracks Added", Value: fmt.Sprintf("%d tracks", addedCount), Inline: ptr(true)},
				discord.EmbedField{Name: "Total Queue", Value: fmt.Sprintf("%d tracks", player.GetQueue().Len()), Inline: ptr(true)},
				discord.EmbedField{Name: "Requested By", Value: e.Message.Author.Username, Inline: ptr(true)},
			).
			WithFooterText("meera queue • meera np")
		b.replyEmbed(e.ChannelID, embed)
		return
	}

	track, err := b.resolveTrack(query, e.Message.Author.Username)
	if err != nil {
		b.reply(e.ChannelID, fmt.Sprintf("couldn't find that track: %v", err))
		return
	}

	isPlaying := player.GetState() == StatePlaying || player.GetState() == StatePaused

	if err := player.AddTrack(track); err != nil {
		b.reply(e.ChannelID, err.Error())
		return
	}

	if isPlaying {
		embed := b.buildAddedEmbed(track, player.GetQueue().Len())
		b.replyEmbed(e.ChannelID, embed)
	} else {
		embed := b.buildNowPlayingEmbed(track, player)
		b.replyEmbed(e.ChannelID, embed)
	}
}

// handleSearch handles: meera search <query>
func (b *Bot) handleSearch(e *events.MessageCreate, args []string) {
	if e.GuildID == nil {
		b.reply(e.ChannelID, "i can only play music inside a server channel.")
		return
	}
	guildID := *e.GuildID

	if len(args) == 0 {
		b.reply(e.ChannelID, "what would you like me to search for? usage: `meera search <query>`")
		return
	}

	vcID, err := b.getUserVoiceChannel(guildID, e.Message.Author.ID)
	if err != nil {
		b.reply(e.ChannelID, "hop into a voice channel first so i know where to join.")
		return
	}

	query := strings.Join(args, " ")
	statusMsg, _ := b.client.Rest.CreateMessage(e.ChannelID, discord.MessageCreate{
		Content: "searching songs for you...",
	})
	clearStatus := func() {
		if statusMsg != nil {
			_ = b.client.Rest.DeleteMessage(e.ChannelID, statusMsg.ID)
			statusMsg = nil
		}
	}
	defer clearStatus()

	results, err := youtube.Search(b.config.YtdlpPath, query, 5)
	if err != nil || len(results) == 0 {
		b.reply(e.ChannelID, fmt.Sprintf("couldn't find any results for **%s**.", query))
		return
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("here's what i found for **%s**:\n\n", query))
	for i, r := range results {
		sb.WriteString(fmt.Sprintf("`%d.` **%s** — %s [%s]\n", i+1, r.Title, r.Uploader, r.Duration))
	}
	sb.WriteString("\nreply with a number `1`–`5` to pick one, or `cancel` to dismiss.")

	msg, err := b.client.Rest.CreateMessage(e.ChannelID, discord.MessageCreate{
		Content: sb.String(),
	})
	if err != nil {
		return
	}

	b.registerPendingSearch(e.Message.Author.ID, e.ChannelID, msg.ID, vcID, guildID, results, e.Message.Author.Username)
}

// handleSearchPick handles user reply picking 1-5 or cancel
func (b *Bot) handleSearchPick(e *events.MessageCreate, pick *pendingSearch) {
	text := strings.TrimSpace(e.Message.Content)

	if strings.ToLower(text) == "cancel" {
		b.clearPendingSearch(e.Message.Author.ID)
		_ = b.client.Rest.DeleteMessage(e.ChannelID, pick.messageID)
		b.reply(e.ChannelID, "alright, cancelled search.")
		return
	}

	idx, err := strconv.Atoi(text)
	if err != nil || idx < 1 || idx > len(pick.results) {
		b.reply(e.ChannelID, fmt.Sprintf("just reply with a number between 1 and %d, or `cancel`.", len(pick.results)))
		return
	}

	b.clearPendingSearch(e.Message.Author.ID)
	_ = b.client.Rest.DeleteMessage(e.ChannelID, pick.messageID)

	chosen := pick.results[idx-1]
	player := b.getOrCreatePlayer(pick.guildID)

	statusMsg, _ := b.client.Rest.CreateMessage(e.ChannelID, discord.MessageCreate{
		Content: "loading that up for you...",
	})
	clearStatus := func() {
		if statusMsg != nil {
			_ = b.client.Rest.DeleteMessage(e.ChannelID, statusMsg.ID)
			statusMsg = nil
		}
	}
	defer clearStatus()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	if err := player.JoinChannel(ctx, pick.vcID); err != nil {
		b.reply(e.ChannelID, fmt.Sprintf("couldn't join your voice channel: %v", err))
		return
	}

	track := &queue.Track{
		Title:       chosen.Title,
		URL:         chosen.URL,
		Duration:    chosen.Duration,
		Thumbnail:   chosen.Thumbnail,
		RequestedBy: pick.requestedBy,
	}

	isPlaying := player.GetState() == StatePlaying || player.GetState() == StatePaused

	if err := player.AddTrack(track); err != nil {
		b.reply(e.ChannelID, err.Error())
		return
	}

	if isPlaying {
		embed := b.buildAddedEmbed(track, player.GetQueue().Len())
		b.replyEmbed(e.ChannelID, embed)
	} else {
		embed := b.buildNowPlayingEmbed(track, player)
		b.replyEmbed(e.ChannelID, embed)
	}
}

// handleSkip handles: meera skip
func (b *Bot) handleSkip(e *events.MessageCreate, args []string) {
	if e.GuildID == nil {
		return
	}
	player, ok := b.getPlayer(*e.GuildID)
	if !ok || player.GetState() == StateIdle {
		b.reply(e.ChannelID, "nothing is playing right now.")
		return
	}
	player.Skip()
	b.reply(e.ChannelID, "skipped that one.")
}

// handleStop handles: meera stop
func (b *Bot) handleStop(e *events.MessageCreate, args []string) {
	if e.GuildID == nil {
		return
	}
	player, ok := b.getPlayer(*e.GuildID)
	if !ok || (player.GetState() == StateIdle && player.GetQueue().IsEmpty()) {
		b.reply(e.ChannelID, "nothing is playing right now.")
		return
	}
	player.Stop()
	b.reply(e.ChannelID, "stopped playback and cleared the queue.")
}

// handlePause handles: meera pause
func (b *Bot) handlePause(e *events.MessageCreate, args []string) {
	if e.GuildID == nil {
		return
	}
	player, ok := b.getPlayer(*e.GuildID)
	if !ok || player.GetState() == StateIdle {
		b.reply(e.ChannelID, "nothing is playing right now.")
		return
	}

	if player.Pause() {
		b.reply(e.ChannelID, "ok done, paused.")
	} else {
		b.reply(e.ChannelID, "ok done, resumed.")
	}
}

// handleResume handles: meera resume
func (b *Bot) handleResume(e *events.MessageCreate, args []string) {
	if e.GuildID == nil {
		return
	}
	player, ok := b.getPlayer(*e.GuildID)
	if !ok || player.GetState() == StateIdle {
		b.reply(e.ChannelID, "nothing is playing right now.")
		return
	}

	if player.GetState() == StatePaused {
		player.Pause()
		b.reply(e.ChannelID, "ok done, resumed.")
	} else {
		b.reply(e.ChannelID, "already playing.")
	}
}

// handleQueue handles: meera queue
func (b *Bot) handleQueue(e *events.MessageCreate, args []string) {
	if e.GuildID == nil {
		return
	}
	player, ok := b.getPlayer(*e.GuildID)
	if !ok || player.GetQueue().IsEmpty() {
		b.reply(e.ChannelID, "the queue is empty right now.")
		return
	}

	q := player.GetQueue()
	current := q.Current()
	upcoming := q.Upcoming()
	loopMode := q.GetLoop()

	fields := make([]discord.EmbedField, 0)
	if current != nil {
		fields = append(fields, discord.EmbedField{
			Name:  "Now Playing",
			Value: fmt.Sprintf("**%s** [%s] — %s", current.Title, current.Duration, current.RequestedBy),
		})
	}

	if len(upcoming) > 0 {
		var sb strings.Builder
		limit := 10
		if len(upcoming) < limit {
			limit = len(upcoming)
		}
		for i, t := range upcoming[:limit] {
			sb.WriteString(fmt.Sprintf("`%d.` **%s** [%s]\n", i+1, t.Title, t.Duration))
		}
		if len(upcoming) > 10 {
			sb.WriteString(fmt.Sprintf("\n*...and %d more tracks*", len(upcoming)-10))
		}
		fields = append(fields, discord.EmbedField{
			Name:  "Up Next",
			Value: sb.String(),
		})
	}

	footerText := fmt.Sprintf("Loop: %s | Preset: %s | Total: %d tracks", loopMode, player.GetPreset(), q.Len())
	embed := discord.NewEmbed().
		WithTitle("Queue").
		WithColor(0x2f3136).
		WithFields(fields...).
		WithFooterText(footerText)

	b.replyEmbed(e.ChannelID, embed)
}

// handleNowPlaying handles: meera np
func (b *Bot) handleNowPlaying(e *events.MessageCreate, args []string) {
	if e.GuildID == nil {
		return
	}
	player, ok := b.getPlayer(*e.GuildID)
	if !ok || player.GetState() == StateIdle {
		b.reply(e.ChannelID, "nothing is playing right now.")
		return
	}

	current := player.GetQueue().Current()
	if current == nil {
		b.reply(e.ChannelID, "nothing is playing right now.")
		return
	}

	embed := b.buildNowPlayingEmbed(current, player)
	b.replyEmbed(e.ChannelID, embed)
}

// handleVolume handles: meera volume [0-200]
func (b *Bot) handleVolume(e *events.MessageCreate, args []string) {
	if e.GuildID == nil {
		return
	}
	player, ok := b.getPlayer(*e.GuildID)
	if !ok {
		b.reply(e.ChannelID, "nothing is playing right now.")
		return
	}

	if len(args) == 0 {
		b.reply(e.ChannelID, fmt.Sprintf("volume is at **%d%%**.", player.GetVolume()))
		return
	}

	vol, err := strconv.Atoi(args[0])
	if err != nil || vol < 0 || vol > 200 {
		b.reply(e.ChannelID, "volume needs to be between `0` and `200`.")
		return
	}

	player.SetVolume(vol)
	b.reply(e.ChannelID, fmt.Sprintf("got it, volume set to **%d%%**.", vol))
}

// handlePreset handles: meera preset [name]
func (b *Bot) handlePreset(e *events.MessageCreate, args []string) {
	if e.GuildID == nil {
		return
	}
	player := b.getOrCreatePlayer(*e.GuildID)

	if len(args) == 0 {
		current := player.GetPreset()
		var sb strings.Builder
		sb.WriteString(fmt.Sprintf("**Current Preset:** `%s`\n\n", current))
		sb.WriteString("**Available Presets:**\n```\n")
		descriptions := map[string]string{
			"enhanced":     "studio clarity & warmth (default)",
			"boom":         "heavy bass beats with crisp highs",
			"bass_boost":   "low-frequency punch",
			"treble_boost": "high-frequency detail",
			"powerful":     "bass & vocal clarity",
			"vocal":        "midrange emphasis",
			"rock":         "dynamic bass & guitar clarity",
			"jazz":         "warm & balanced tone",
			"classical":    "wide dynamic range",
			"electronic":   "extended sub-bass & highs",
			"flat":         "uncolored direct audio",
		}
		for _, name := range GetAvailablePresets() {
			marker := "  "
			if name == current {
				marker = "* "
			}
			desc := descriptions[name]
			sb.WriteString(fmt.Sprintf("%s%-14s %s\n", marker, name, desc))
		}
		sb.WriteString("```\nChange preset: `meera preset <name>`")

		embed := discord.NewEmbed().
			WithTitle("Audio Presets").
			WithDescription(sb.String()).
			WithColor(0x2f3136)

		b.replyEmbed(e.ChannelID, embed)
		return
	}

	name := strings.ToLower(args[0])
	applied, err := player.SetPreset(name)
	if err != nil {
		b.reply(e.ChannelID, fmt.Sprintf("i don't recognize preset `%s`. type `meera preset` to see options.", name))
		return
	}

	b.reply(e.ChannelID, fmt.Sprintf("switched the eq preset to **%s**.", applied))
}

// handleLoop handles: meera loop [off|track|queue]
func (b *Bot) handleLoop(e *events.MessageCreate, args []string) {
	if e.GuildID == nil {
		return
	}
	player, ok := b.getPlayer(*e.GuildID)
	if !ok {
		b.reply(e.ChannelID, "nothing is playing right now.")
		return
	}

	q := player.GetQueue()
	current := q.GetLoop()

	if len(args) == 0 {
		switch current {
		case queue.LoopOff:
			q.SetLoop(queue.LoopTrack)
			b.reply(e.ChannelID, "looping this track.")
		case queue.LoopTrack:
			q.SetLoop(queue.LoopQueue)
			b.reply(e.ChannelID, "looping the whole queue.")
		case queue.LoopQueue:
			q.SetLoop(queue.LoopOff)
			b.reply(e.ChannelID, "loop turned off.")
		}
		return
	}

	switch strings.ToLower(args[0]) {
	case "off":
		q.SetLoop(queue.LoopOff)
		b.reply(e.ChannelID, "loop turned off.")
	case "track", "song":
		q.SetLoop(queue.LoopTrack)
		b.reply(e.ChannelID, "looping this track.")
	case "queue", "all":
		q.SetLoop(queue.LoopQueue)
		b.reply(e.ChannelID, "looping the whole queue.")
	default:
		b.reply(e.ChannelID, "usage: `meera loop [off|track|queue]`")
	}
}

// handleShuffle handles: meera shuffle
func (b *Bot) handleShuffle(e *events.MessageCreate, args []string) {
	if e.GuildID == nil {
		return
	}
	player, ok := b.getPlayer(*e.GuildID)
	if !ok || player.GetQueue().Len() <= 1 {
		b.reply(e.ChannelID, "nothing in the queue to shuffle.")
		return
	}

	player.GetQueue().Shuffle()
	b.reply(e.ChannelID, "shuffled the queue for you.")
}

// handleRemove handles: meera remove <pos>
func (b *Bot) handleRemove(e *events.MessageCreate, args []string) {
	if e.GuildID == nil {
		return
	}
	if len(args) == 0 {
		b.reply(e.ChannelID, "tell me which track number to remove: `meera remove <position>`")
		return
	}

	player, ok := b.getPlayer(*e.GuildID)
	if !ok || player.GetQueue().IsEmpty() {
		b.reply(e.ChannelID, "nothing in the queue to remove.")
		return
	}

	pos, err := strconv.Atoi(args[0])
	if err != nil || pos < 1 {
		b.reply(e.ChannelID, "give me a valid track number from the queue.")
		return
	}

	removed, err := player.GetQueue().Remove(pos)
	if err != nil {
		b.reply(e.ChannelID, err.Error())
		return
	}

	b.reply(e.ChannelID, fmt.Sprintf("removed **%s** from the queue.", removed.Title))
}

// handleClear handles: meera clear
func (b *Bot) handleClear(e *events.MessageCreate, args []string) {
	if e.GuildID == nil {
		return
	}
	player, ok := b.getPlayer(*e.GuildID)
	if !ok || player.GetQueue().Len() <= 1 {
		b.reply(e.ChannelID, "queue is already empty.")
		return
	}

	player.GetQueue().Clear()
	b.reply(e.ChannelID, "cleared out the upcoming queue.")
}

// handleMove handles: meera move <from> <to>
func (b *Bot) handleMove(e *events.MessageCreate, args []string) {
	if e.GuildID == nil {
		return
	}
	if len(args) < 2 {
		b.reply(e.ChannelID, "tell me where to move it: `meera move <from> <to>`")
		return
	}

	player, ok := b.getPlayer(*e.GuildID)
	if !ok || player.GetQueue().Len() <= 1 {
		b.reply(e.ChannelID, "nothing in the queue to move.")
		return
	}

	from, err1 := strconv.Atoi(args[0])
	to, err2 := strconv.Atoi(args[1])
	if err1 != nil || err2 != nil || from < 1 || to < 1 {
		b.reply(e.ChannelID, "give me valid track numbers to move between.")
		return
	}

	if err := player.GetQueue().Move(from, to); err != nil {
		b.reply(e.ChannelID, err.Error())
		return
	}

	b.reply(e.ChannelID, fmt.Sprintf("moved track from position %d to %d.", from, to))
}

// handleDisconnect handles: meera disconnect / dc
func (b *Bot) handleDisconnect(e *events.MessageCreate, args []string) {
	if e.GuildID == nil {
		return
	}
	player, ok := b.getPlayer(*e.GuildID)
	if !ok || !player.IsConnected() {
		b.reply(e.ChannelID, "i'm not in a voice channel right now.")
		return
	}

	player.Disconnect(context.Background())
	b.reply(e.ChannelID, "leaving the voice channel now, see you later.")
}

// handleHelp handles: meera help
func (b *Bot) handleHelp(e *events.MessageCreate, args []string) {
	embed := discord.NewEmbed().
		WithTitle("Meera Commands").
		WithDescription("Prefix: `meera`").
		WithColor(0x2f3136).
		WithFields(
			discord.EmbedField{
				Name: "Playback",
				Value: "```\nmeera play <query/URL>  — Play a song or add to queue\nmeera search <query>    — Search YouTube & pick a result\nmeera skip              — Skip current song\nmeera stop              — Stop & clear queue\nmeera pause             — Pause / Resume\nmeera resume            — Resume playback\n```",
			},
			discord.EmbedField{
				Name: "Queue",
				Value: "```\nmeera queue             — Show the queue\nmeera np / nowplaying   — Show current song\nmeera shuffle           — Shuffle upcoming tracks\nmeera loop [off|track|queue] — Set loop mode\nmeera remove <pos>      — Remove track at position\nmeera move <from> <to>  — Move track in queue\nmeera clear             — Clear upcoming queue\n```",
			},
			discord.EmbedField{
				Name: "Audio",
				Value: "```\nmeera preset [name]     — Set audio EQ (enhanced, boom, bass_boost, etc.)\nmeera volume [0-200]    — Get/set volume\n```",
			},
			discord.EmbedField{
				Name: "Connection",
				Value: "```\nmeera disconnect / dc   — Leave voice channel\nmeera help              — Show this message\n```",
			},
		).
		WithFooterText("Meera Music Bot • Go + Disgo + DAVE E2EE")

	b.replyEmbed(e.ChannelID, embed)
}

// ── Helpers ──────────────────────────────────────────────────────────────────

func (b *Bot) resolveTrack(query, requestedBy string) (*queue.Track, error) {
	isURL := strings.HasPrefix(query, "http://") || strings.HasPrefix(query, "https://")

	if isURL {
		info, err := youtube.GetInfo(b.config.YtdlpPath, query)
		if err != nil {
			return nil, fmt.Errorf("could not get info for URL: %w", err)
		}
		url := info.WebpageURL
		if url == "" {
			url = query
		}
		return &queue.Track{
			Title:       info.Title,
			URL:         url,
			Duration:    formatDuration(info.Duration),
			Thumbnail:   info.Thumbnail,
			RequestedBy: requestedBy,
		}, nil
	}

	results, err := youtube.Search(b.config.YtdlpPath, query, 1)
	if err != nil || len(results) == 0 {
		return nil, fmt.Errorf("no results found for: %s", query)
	}

	r := results[0]
	return &queue.Track{
		Title:       r.Title,
		URL:         r.URL,
		Duration:    r.Duration,
		Thumbnail:   r.Thumbnail,
		RequestedBy: requestedBy,
	}, nil
}

func formatDuration(secs float64) string {
	s := int(secs)
	if s <= 0 {
		return "?"
	}
	h := s / 3600
	m := (s % 3600) / 60
	sec := s % 60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, sec)
	}
	return fmt.Sprintf("%d:%02d", m, sec)
}

func (b *Bot) buildNowPlayingEmbed(track *queue.Track, player *Player) discord.Embed {
	var elapsedStr string
	if player.TrackStarted().IsZero() {
		elapsedStr = "0:00"
	} else {
		elapsed := time.Since(player.TrackStarted()).Truncate(time.Second)
		elapsedStr = formatDuration(elapsed.Seconds())
	}

	embed := discord.NewEmbed().
		WithTitle("Now Playing").
		WithDescription(fmt.Sprintf("**[%s](%s)**", track.Title, track.URL)).
		WithColor(0x2f3136).
		WithFields(
			discord.EmbedField{Name: "Duration", Value: track.Duration, Inline: ptr(true)},
			discord.EmbedField{Name: "Elapsed", Value: elapsedStr, Inline: ptr(true)},
			discord.EmbedField{Name: "Requested By", Value: track.RequestedBy, Inline: ptr(true)},
			discord.EmbedField{Name: "Volume", Value: fmt.Sprintf("%d%%", player.GetVolume()), Inline: ptr(true)},
			discord.EmbedField{Name: "Preset", Value: player.GetPreset(), Inline: ptr(true)},
			discord.EmbedField{Name: "Loop", Value: player.GetQueue().GetLoop().String(), Inline: ptr(true)},
			discord.EmbedField{Name: "Queue", Value: fmt.Sprintf("%d tracks", player.GetQueue().Len()), Inline: ptr(true)},
		).
		WithFooterText("meera np • meera skip • meera queue")

	if track.Thumbnail != "" {
		embed = embed.WithThumbnail(track.Thumbnail)
	}
	return embed
}

func (b *Bot) buildAddedEmbed(track *queue.Track, queueLen int) discord.Embed {
	return discord.NewEmbed().
		WithTitle("Added to Queue").
		WithDescription(fmt.Sprintf("**[%s](%s)**", track.Title, track.URL)).
		WithColor(0x2f3136).
		WithFields(
			discord.EmbedField{Name: "Duration", Value: track.Duration, Inline: ptr(true)},
			discord.EmbedField{Name: "Position", Value: fmt.Sprintf("#%d", queueLen), Inline: ptr(true)},
			discord.EmbedField{Name: "Requested By", Value: track.RequestedBy, Inline: ptr(true)},
		)
}

func ptr[T any](v T) *T {
	return &v
}

func (b *Bot) reply(channelID snowflake.ID, content string) {
	_, err := b.client.Rest.CreateMessage(channelID, discord.MessageCreate{
		Content: content,
	})
	if err != nil {
		log.Printf("[meera] Failed to send message: %v", err)
	}
}

func (b *Bot) replyEmbed(channelID snowflake.ID, embed discord.Embed) {
	_, err := b.client.Rest.CreateMessage(channelID, discord.MessageCreate{
		Embeds: []discord.Embed{embed},
	})
	if err != nil {
		log.Printf("[meera] Failed to send embed: %v", err)
	}
}
