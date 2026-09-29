# Meera — Discord Music Bot

A Discord music bot built in **Go**, using the same techniques as the `dj-alok` local music player:
- `yt-dlp` subprocess for YouTube search + stream URL extraction
- `bufio.Scanner` for real-time output parsing  
- `sync.RWMutex` for thread-safe state management
- `os/exec` goroutine pattern for background processes
- JSON config loading

---

## Features

| Command | Description |
|---|---|
| `meera play <query/URL>` | Play a song immediately or add to queue |
| `meera search <query>` | Search YouTube, pick from 5 results |
| `meera skip` | Skip current song |
| `meera stop` | Stop playback and clear queue |
| `meera pause` / `meera resume` | Pause / resume |
| `meera queue` | Show current queue |
| `meera np` | Show now playing info |
| `meera volume [0-200]` | Get or set volume |
| `meera loop [off\|track\|queue]` | Set loop mode |
| `meera shuffle` | Shuffle upcoming queue |
| `meera remove <pos>` | Remove track at position |
| `meera move <from> <to>` | Move track in queue |
| `meera clear` | Clear upcoming queue |
| `meera disconnect` | Leave voice channel |
| `meera help` | Show all commands |

---

## Quick Start

### 1. Create a Discord Bot

1. Go to [Discord Developer Portal](https://discord.com/developers/applications)
2. New Application → Bot → Copy token
3. Under **Bot → Privileged Gateway Intents**, enable:
   - ✅ **Message Content Intent** (required for prefix commands)
   - ✅ **Server Members Intent**
4. Invite URL (OAuth2 → URL Generator):
   - Scopes: `bot`
   - Permissions: `Send Messages`, `Connect`, `Speak`, `Read Message History`

### 2. Configure

Edit `config.json`:
```json
{
  "discord_token": "YOUR_BOT_TOKEN_HERE",
  "prefix": "meera ",
  "ytdlp_path": "yt-dlp",
  "ffmpeg_path": "ffmpeg",
  "max_queue_size": 100,
  "default_volume": 100,
  "inactivity_timeout_minutes": 5
}
```

### 3. Run with Docker (Recommended)

```bash
# Build and start
docker compose up -d

# View logs
docker compose logs -f

# Stop
docker compose down
```

### 4. Run Locally (without Docker)

Requirements: Go 1.21+, `yt-dlp`, `ffmpeg`, Opus library

```bash
# Install dependencies
go mod tidy

# Build
CGO_ENABLED=1 go build -o meera-bot .

# Run
./meera-bot -config config.json
```

---

## Architecture

```
meera-bot/
├── main.go           ← Entry point + signal handling (mirrors dj-alok/main.go)
├── config.go         ← Config struct + JSON loading
├── bot/
│   ├── bot.go        ← Discord message router, per-guild player map
│   ├── commands.go   ← All command handlers
│   └── player.go     ← Per-guild audio player (goroutine + ffmpeg + gopus)
├── youtube/
│   └── search.go     ← yt-dlp search + stream URL extraction
├── queue/
│   └── queue.go      ← Thread-safe queue with loop/shuffle/move
├── Dockerfile        ← Multi-stage build
├── docker-compose.yml
└── config.json
```

### Audio Pipeline

```
YouTube URL
    ↓ yt-dlp --get-url
Direct Stream URL (webm/opus/mp4)
    ↓ ffmpeg (decode → PCM s16le 48kHz stereo)
Raw PCM frames
    ↓ gopus encoder
Opus packets
    ↓ discordgo VoiceConnection.OpusSend
Discord Voice Channel
```

---

## Updating yt-dlp (important!)

YouTube frequently changes. Keep yt-dlp updated:

```bash
# Inside the running container
docker compose exec meera-bot pip3 install --upgrade yt-dlp

# Or rebuild the image
docker compose build --no-cache && docker compose up -d
```
