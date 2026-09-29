package bot

import (
	"fmt"
	"log"
	"meera-bot/youtube"
	"strings"
	"sync"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"
)

// pendingSearch holds an in-flight search waiting for a user to pick a result
type pendingSearch struct {
	results     []*youtube.SearchResult
	messageID   snowflake.ID
	channelID   snowflake.ID
	vcID        snowflake.ID
	guildID     snowflake.ID
	requestedBy string
	expiresAt   time.Time
}

// Bot holds the Disgo client, configuration, and guild players
type Bot struct {
	client *bot.Client
	config *BotConfig

	// Per-guild players
	playersMu sync.RWMutex
	players   map[snowflake.ID]*Player

	// Pending search sessions
	searchMu        sync.RWMutex
	pendingSearches map[snowflake.ID]*pendingSearch
}

// BotConfig holds bot runtime parameters
type BotConfig struct {
	Prefix                   string
	YtdlpPath                string
	FfmpegPath               string
	MaxQueueSize             int
	DefaultVolume            int
	InactivityTimeoutMinutes int
}

// New creates a new Bot instance and registers event listeners with Disgo
func New(client *bot.Client, cfg *BotConfig) *Bot {
	b := &Bot{
		client:          client,
		config:          cfg,
		players:         make(map[snowflake.ID]*Player),
		pendingSearches: make(map[snowflake.ID]*pendingSearch),
	}

	client.AddEventListeners(bot.NewListenerFunc(b.onMessage))

	return b
}

// onMessage routes incoming messages to command handlers
func (b *Bot) onMessage(e *events.MessageCreate) {
	if e.Message.Author.Bot {
		return
	}

	go b.handleMessage(e)
}

func (b *Bot) handleMessage(e *events.MessageCreate) {
	content := e.Message.Content

	// Check if user is responding to an active search
	b.searchMu.RLock()
	pending, hasPending := b.pendingSearches[e.Message.Author.ID]
	b.searchMu.RUnlock()

	if hasPending && e.ChannelID == pending.channelID {
		if time.Now().Before(pending.expiresAt) {
			b.handleSearchPick(e, pending)
			return
		}
		b.clearPendingSearch(e.Message.Author.ID)
	}

	// Check prefix
	prefix := b.config.Prefix
	lower := strings.ToLower(content)

	if !strings.HasPrefix(lower, strings.ToLower(prefix)) {
		return
	}

	rest := strings.TrimSpace(content[len(prefix):])
	parts := strings.Fields(rest)
	if len(parts) == 0 {
		return
	}

	cmd := strings.ToLower(parts[0])
	args := parts[1:]

	guildStr := "DM"
	if e.GuildID != nil {
		guildStr = e.GuildID.String()
	}
	log.Printf("[meera] Guild %s | User %s | Cmd: %s | Args: %v", guildStr, e.Message.Author.Username, cmd, args)

	switch cmd {
	case "play", "p":
		b.handlePlay(e, args)
	case "search", "find", "s":
		b.handleSearch(e, args)
	case "skip", "next":
		b.handleSkip(e, args)
	case "stop":
		b.handleStop(e, args)
	case "pause":
		b.handlePause(e, args)
	case "resume":
		b.handleResume(e, args)
	case "queue", "q":
		b.handleQueue(e, args)
	case "nowplaying", "np", "current":
		b.handleNowPlaying(e, args)
	case "volume", "vol", "v":
		b.handleVolume(e, args)
	case "preset", "eq":
		b.handlePreset(e, args)
	case "loop", "repeat":
		b.handleLoop(e, args)
	case "shuffle":
		b.handleShuffle(e, args)
	case "remove", "rm", "del":
		b.handleRemove(e, args)
	case "clear":
		b.handleClear(e, args)
	case "move", "mv":
		b.handleMove(e, args)
	case "disconnect", "dc", "leave", "bye":
		b.handleDisconnect(e, args)
	case "help", "h", "commands":
		b.handleHelp(e, args)
	default:
		b.reply(e.ChannelID, "not sure what you mean. type `meera help` to see what i can do.")
	}
}

// getOrCreatePlayer returns the player for a guild, creating if needed
func (b *Bot) getOrCreatePlayer(guildID snowflake.ID) *Player {
	b.playersMu.Lock()
	defer b.playersMu.Unlock()

	if p, ok := b.players[guildID]; ok {
		return p
	}

	p := NewPlayer(
		guildID,
		b.client,
		b.config.YtdlpPath,
		b.config.FfmpegPath,
		b.config.MaxQueueSize,
		b.config.DefaultVolume,
		b.config.InactivityTimeoutMinutes,
	)
	b.players[guildID] = p
	return p
}

// getPlayer returns the player for a guild if it exists
func (b *Bot) getPlayer(guildID snowflake.ID) (*Player, bool) {
	b.playersMu.RLock()
	defer b.playersMu.RUnlock()
	p, ok := b.players[guildID]
	return p, ok
}

// getUserVoiceChannel finds the voice channel the user is currently in
func (b *Bot) getUserVoiceChannel(guildID, userID snowflake.ID) (snowflake.ID, error) {
	vs, ok := b.client.Caches.VoiceState(guildID, userID)
	if !ok || vs.ChannelID == nil {
		return 0, fmt.Errorf("user is not in a voice channel")
	}
	return *vs.ChannelID, nil
}

// registerPendingSearch stores an active search session for a user
func (b *Bot) registerPendingSearch(userID, channelID, messageID, vcID, guildID snowflake.ID, results []*youtube.SearchResult, requestedBy string) {
	b.searchMu.Lock()
	defer b.searchMu.Unlock()

	b.pendingSearches[userID] = &pendingSearch{
		results:     results,
		messageID:   messageID,
		channelID:   channelID,
		vcID:        vcID,
		guildID:     guildID,
		requestedBy: requestedBy,
		expiresAt:   time.Now().Add(30 * time.Second),
	}
}

// clearPendingSearch removes an active search session
func (b *Bot) clearPendingSearch(userID snowflake.ID) {
	b.searchMu.Lock()
	defer b.searchMu.Unlock()
	delete(b.pendingSearches, userID)
}
