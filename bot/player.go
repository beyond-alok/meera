package bot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"meera-bot/queue"
	"meera-bot/youtube"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
	"layeh.com/gopus"
)

const (
	channels   = 2
	sampleRate = 48000
	frameSize  = 960  // 20ms at 48kHz
	maxBytes   = 3840 // frameSize * channels * 2 bytes per sample
)

// PlayerState tracks playback state
type PlayerState int

const (
	StateIdle PlayerState = iota
	StatePlaying
	StatePaused
	StateStopped
)

func (s PlayerState) String() string {
	switch s {
	case StatePlaying:
		return "Playing"
	case StatePaused:
		return "Paused"
	default:
		return "Idle"
	}
}

// Player manages audio playback for a single guild.
type Player struct {
	mu     sync.RWMutex
	playMu sync.Mutex // Prevents concurrent track transition races

	guildID    snowflake.ID
	client     *bot.Client
	conn       voice.Conn
	queue      *queue.Queue
	state      PlayerState
	volume     float32 // 0.0 to 2.0 (100 = 1.0)
	preset     string  // EQ preset name (e.g. "enhanced")
	ffmpegPath string
	ytdlpPath  string

	// Streaming process
	ffmpegCmd    *exec.Cmd
	ffmpegOut    io.ReadCloser
	currentTrack *queue.Track
	trackStarted time.Time
	lastActive   time.Time

	// Opus encoding
	encoder *gopus.Encoder
	pcmBuf  []int16
	rawBuf  []byte

	// Inactivity timeout
	inactivityTimeout time.Duration
}

// NewPlayer creates a player for a guild
func NewPlayer(guildID snowflake.ID, client *bot.Client, ytdlpPath, ffmpegPath string, maxQueueSize, defaultVolume int, inactivityMinutes int) *Player {
	enc, err := gopus.NewEncoder(sampleRate, channels, gopus.Audio)
	if err != nil {
		log.Printf("[meera] Warning: failed to create opus encoder: %v", err)
	}

	p := &Player{
		guildID:           guildID,
		client:            client,
		queue:             queue.New(maxQueueSize),
		state:             StateIdle,
		volume:            float32(defaultVolume) / 100.0,
		preset:            "enhanced",
		ffmpegPath:        ffmpegPath,
		ytdlpPath:         ytdlpPath,
		encoder:           enc,
		pcmBuf:            make([]int16, frameSize*channels),
		rawBuf:            make([]byte, frameSize*channels*2),
		inactivityTimeout: time.Duration(inactivityMinutes) * time.Minute,
		lastActive:        time.Now(),
	}

	go p.watchInactivity()
	return p
}

// JoinChannel connects to the specified voice channel using Disgo
func (p *Player) JoinChannel(ctx context.Context, channelID snowflake.ID) error {
	p.mu.Lock()
	if p.conn != nil && p.conn.ChannelID() != nil && *p.conn.ChannelID() == channelID {
		p.mu.Unlock()
		return nil
	}
	p.mu.Unlock()

	var lastErr error
	for attempt := 1; attempt <= 2; attempt++ {
		p.mu.Lock()
		if p.conn != nil {
			p.conn.Close(ctx)
			p.conn = nil
		}
		p.conn = p.client.VoiceManager.CreateConn(p.guildID)
		conn := p.conn
		p.mu.Unlock()

		openCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
		err := conn.Open(openCtx, channelID, false, true)
		cancel()

		if err == nil {
			conn.SetOpusFrameProvider(p)
			return nil
		}
		lastErr = err
		log.Printf("[meera] Guild %s: JoinChannel attempt %d error: %v", p.guildID, attempt, err)
		time.Sleep(300 * time.Millisecond)
	}

	p.mu.Lock()
	if p.conn != nil {
		p.conn.Close(ctx)
		p.conn = nil
	}
	p.mu.Unlock()

	return lastErr
}

// Disconnect leaves the voice channel and cleans up
func (p *Player) Disconnect(ctx context.Context) {
	p.Stop()

	p.mu.Lock()
	defer p.mu.Unlock()

	if p.conn != nil {
		p.conn.Close(ctx)
		p.conn = nil
	}
}

// ProvideOpusFrame is called by Disgo every 20ms to fetch an audio frame.
func (p *Player) ProvideOpusFrame() ([]byte, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.state != StatePlaying || p.ffmpegOut == nil {
		return nil, nil // Silence
	}

	// Read 1 frame of PCM audio
	_, err := io.ReadFull(p.ffmpegOut, p.rawBuf)
	if err != nil {
		if err == io.EOF || errors.Is(err, io.ErrUnexpectedEOF) {
			trackTitle := "track"
			if p.currentTrack != nil {
				trackTitle = p.currentTrack.Title
			}
			log.Printf("[meera] Guild %s: finished stream %q after %v", p.guildID, trackTitle, time.Since(p.trackStarted).Truncate(time.Second))

			// Immediately clean up handle to prevent subsequent frames from re-triggering playNext
			if p.ffmpegOut != nil {
				_ = p.ffmpegOut.Close()
				p.ffmpegOut = nil
			}
			p.state = StateIdle
			go p.playNext()
			return nil, nil
		}
		return nil, err
	}

	// Convert bytes to int16 PCM
	for i := 0; i < len(p.pcmBuf); i++ {
		p.pcmBuf[i] = int16(p.rawBuf[2*i]) | int16(p.rawBuf[2*i+1])<<8
	}

	// Apply volume
	if p.volume != 1.0 {
		for i := range p.pcmBuf {
			sample := float32(p.pcmBuf[i]) * p.volume
			if sample > 32767 {
				sample = 32767
			} else if sample < -32768 {
				sample = -32768
			}
			p.pcmBuf[i] = int16(sample)
		}
	}

	if p.encoder == nil {
		return nil, fmt.Errorf("opus encoder not initialized")
	}

	// Encode to Opus
	opusData, err := p.encoder.Encode(p.pcmBuf, frameSize, maxBytes)
	if err != nil {
		return nil, err
	}

	return opusData, nil
}

// Close closes the frame provider
func (p *Player) Close() {
	p.Stop()
}

// AddTrack adds a track to the queue and starts playback if idle
func (p *Player) AddTrack(t *queue.Track) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	if err := p.queue.Add(t); err != nil {
		return err
	}

	if p.state == StateIdle || p.state == StateStopped {
		p.state = StatePlaying
		go p.playNext()
	}
	return nil
}

// AddTracks adds multiple tracks to the queue in a batch and starts playback if idle
func (p *Player) AddTracks(tracks []*queue.Track) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	added := 0
	for _, t := range tracks {
		if err := p.queue.Add(t); err == nil {
			added++
		}
	}

	if added > 0 && (p.state == StateIdle || p.state == StateStopped) {
		p.state = StatePlaying
		go p.playNext()
	}
	return added, nil
}

// Skip skips the currently playing track
func (p *Player) Skip() {
	p.stopCurrentStream()
	go p.playNext()
}

// Stop stops playback and clears the queue
func (p *Player) Stop() {
	p.mu.Lock()
	p.state = StateStopped
	p.mu.Unlock()

	p.queue.ClearAll()
	p.stopCurrentStream()

	p.mu.Lock()
	p.state = StateIdle
	p.mu.Unlock()
}

// Pause toggles pause state
func (p *Player) Pause() bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.state == StatePlaying {
		p.state = StatePaused
		return true
	} else if p.state == StatePaused {
		p.state = StatePlaying
		return false
	}
	return false
}

// SetVolume sets the volume (0-200)
func (p *Player) SetVolume(vol int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.volume = float32(vol) / 100.0
}

// GetVolume returns current volume (0-200)
func (p *Player) GetVolume() int {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return int(p.volume * 100)
}

// GetState returns current playback state
func (p *Player) GetState() PlayerState {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.state
}

// GetQueue returns the track queue
func (p *Player) GetQueue() *queue.Queue {
	return p.queue
}

// Audio EQ Presets (matching dj-alok 10-band studio equalizer)
var (
	eqFrequencies = [10]int{32, 64, 125, 250, 500, 1000, 2000, 4000, 8000, 16000}
	eqPresets     = map[string][10]float64{
		"enhanced":     {2, 1, 0, -1, 0, 1, 2, 1.5, 2, 1},
		"boom":         {8, 6, 1, -1, 0, 3, 3, 1.5, 2, 1},
		"bass_boost":   {6, 5, 3, 1, 0, 0, 0, 0, 0, 0},
		"treble_boost": {0, 0, 0, 0, 0, 1, 2, 3, 4, 3},
		"powerful":     {5, 4, 2, 0, 1, 2.5, 3.5, 3, 3, 2},
		"vocal":        {0, -1, -1, 1, 2, 3, 2, 1, 0, 0},
		"rock":         {4, 3, 1, 0, -1, 0, 1, 2, 3, 2},
		"jazz":         {2, 1, 1, 0, 0, 0, 1, 2, 2, 1},
		"classical":    {3, 2, 1, 0, 0, 0, 1, 2, 3, 2},
		"electronic":   {4, 3, 1, 0, -1, 0, 2, 3, 4, 3},
		"flat":         {0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
	}
)

func BuildEQFilter(preset string) string {
	gains, ok := eqPresets[preset]
	if !ok {
		gains = eqPresets["enhanced"]
	}

	var parts []string
	for i, f := range eqFrequencies {
		g := gains[i]
		if g != 0 {
			parts = append(parts, fmt.Sprintf("equalizer=f=%d:t=q:w=1:g=%v", f, g))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, ",")
}

// SetPreset sets the EQ preset name and restarts the active ffmpeg stream at current position if playing
func (p *Player) SetPreset(name string) (string, error) {
	clean := strings.ToLower(strings.TrimSpace(name))
	if _, ok := eqPresets[clean]; !ok {
		return "", fmt.Errorf("unknown preset %q", name)
	}

	p.mu.Lock()
	p.preset = clean
	curState := p.state
	curTrack := p.currentTrack
	elapsed := time.Since(p.trackStarted)
	p.mu.Unlock()

	// If currently playing, live-restart stream with new preset at current seek point
	if curState == StatePlaying && curTrack != nil && curTrack.StreamURL != "" {
		go p.restartStreamAt(curTrack, elapsed)
	}

	return clean, nil
}

// GetPreset returns the current preset name
func (p *Player) GetPreset() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.preset == "" {
		return "enhanced"
	}
	return p.preset
}

// GetAvailablePresets returns the list of all supported presets
func GetAvailablePresets() []string {
	return []string{
		"enhanced", "boom", "bass_boost", "treble_boost",
		"powerful", "vocal", "rock", "jazz", "classical", "electronic", "flat",
	}
}

func (p *Player) restartStreamAt(track *queue.Track, seek time.Duration) {
	p.playMu.Lock()
	defer p.playMu.Unlock()

	p.stopCurrentStream()

	p.mu.Lock()
	p.currentTrack = track
	p.trackStarted = time.Now().Add(-seek)
	p.lastActive = time.Now()
	p.mu.Unlock()

	filter := BuildEQFilter(p.GetPreset())

	args := []string{
		"-reconnect", "1",
		"-reconnect_streamed", "1",
		"-reconnect_delay_max", "5",
	}
	if seek > time.Second {
		seekSecs := fmt.Sprintf("%.2f", seek.Seconds())
		args = append(args, "-ss", seekSecs)
	}
	args = append(args, "-i", track.StreamURL, "-vn")
	if filter != "" {
		args = append(args, "-af", filter)
	}
	args = append(args,
		"-f", "s16le",
		"-ar", "48000",
		"-ac", "2",
		"-loglevel", "warning",
		"pipe:1",
	)

	cmd := exec.Command(p.ffmpegPath, args...)
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		log.Printf("[meera] Guild %s: restart ffmpeg stdout pipe error: %v", p.guildID, err)
		go p.playNext()
		return
	}
	if err := cmd.Start(); err != nil {
		log.Printf("[meera] Guild %s: failed to restart ffmpeg: %v", p.guildID, err)
		go p.playNext()
		return
	}

	p.mu.Lock()
	p.ffmpegCmd = cmd
	p.ffmpegOut = stdout
	p.state = StatePlaying
	p.mu.Unlock()
}

// TrackStarted returns when current track began playing
func (p *Player) TrackStarted() time.Time {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.trackStarted
}

// IsConnected returns true if connected to voice
func (p *Player) IsConnected() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.conn != nil && p.conn.ChannelID() != nil
}

// stopCurrentStream stops the running ffmpeg process safely
func (p *Player) stopCurrentStream() {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.ffmpegCmd != nil && p.ffmpegCmd.Process != nil {
		_ = p.ffmpegCmd.Process.Kill()
		_ = p.ffmpegCmd.Wait()
		p.ffmpegCmd = nil
	}
	if p.ffmpegOut != nil {
		_ = p.ffmpegOut.Close()
		p.ffmpegOut = nil
	}
	p.currentTrack = nil
}

// playNext advances the queue and starts streaming the next track.
// Guarded by playMu to prevent concurrent track startup races.
func (p *Player) playNext() {
	p.playMu.Lock()
	defer p.playMu.Unlock()

	p.stopCurrentStream()

	track := p.queue.Next()
	if track == nil {
		p.mu.Lock()
		p.state = StateIdle
		p.lastActive = time.Now()
		p.mu.Unlock()
		return
	}

	p.mu.Lock()
	p.currentTrack = track
	p.trackStarted = time.Now()
	p.lastActive = time.Now()
	p.mu.Unlock()

	log.Printf("[meera] Guild %s: streaming %q (preset: %s)", p.guildID, track.Title, p.GetPreset())

	// Fetch stream URL via yt-dlp if needed
	streamURL := track.StreamURL
	if streamURL == "" {
		_, url, err := youtube.GetStreamURL(p.ytdlpPath, track.URL)
		if err != nil {
			log.Printf("[meera] Guild %s: failed to get stream URL for %q: %v", p.guildID, track.Title, err)
			go p.playNext()
			return
		}
		streamURL = url
		track.StreamURL = url
	}

	// Check if playback was stopped while fetching URL
	p.mu.RLock()
	curState := p.state
	p.mu.RUnlock()
	if curState == StateStopped {
		return
	}

	filter := BuildEQFilter(p.GetPreset())

	args := []string{
		"-reconnect", "1",
		"-reconnect_streamed", "1",
		"-reconnect_delay_max", "5",
		"-i", streamURL,
		"-vn",
	}
	if filter != "" {
		args = append(args, "-af", filter)
	}
	args = append(args,
		"-f", "s16le",
		"-ar", "48000",
		"-ac", "2",
		"-loglevel", "warning",
		"pipe:1",
	)

	// Launch ffmpeg
	cmd := exec.Command(p.ffmpegPath, args...)
	cmd.Stderr = os.Stderr

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		log.Printf("[meera] Guild %s: ffmpeg stdout pipe error: %v", p.guildID, err)
		go p.playNext()
		return
	}

	if err := cmd.Start(); err != nil {
		log.Printf("[meera] Guild %s: failed to start ffmpeg: %v", p.guildID, err)
		go p.playNext()
		return
	}

	p.mu.Lock()
	p.ffmpegCmd = cmd
	p.ffmpegOut = stdout
	p.state = StatePlaying
	p.mu.Unlock()
}

// watchInactivity automatically disconnects after idle timeout
func (p *Player) watchInactivity() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for range ticker.C {
		p.mu.RLock()
		state := p.state
		lastActive := p.lastActive
		timeout := p.inactivityTimeout
		connected := p.conn != nil && p.conn.ChannelID() != nil
		p.mu.RUnlock()

		if !connected {
			continue
		}

		if state == StateIdle && time.Since(lastActive) > timeout {
			log.Printf("[meera] Guild %s: disconnecting due to inactivity", p.guildID)
			p.Disconnect(context.Background())
		}
	}
}
