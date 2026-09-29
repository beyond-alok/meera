package main

import (
	"encoding/json"
	"log"
	"os"
)

// Config holds all configuration for meera-bot
type Config struct {
	DiscordToken              string `json:"discord_token"`
	Prefix                   string `json:"prefix"`
	YtdlpPath                string `json:"ytdlp_path"`
	FfmpegPath               string `json:"ffmpeg_path"`
	MaxQueueSize             int    `json:"max_queue_size"`
	DefaultVolume            int    `json:"default_volume"`
	InactivityTimeoutMinutes int    `json:"inactivity_timeout_minutes"`
}

// LoadConfig reads config from a JSON file or environment variables
func LoadConfig(path string) (*Config, error) {
	// Defaults
	cfg := &Config{
		Prefix:                   "meera ",
		YtdlpPath:                "yt-dlp",
		FfmpegPath:               "ffmpeg",
		MaxQueueSize:             100,
		DefaultVolume:            100,
		InactivityTimeoutMinutes: 5,
	}

	var readErr error
	data, err := os.ReadFile(path)
	if err == nil {
		if jsonErr := json.Unmarshal(data, cfg); jsonErr != nil {
			log.Printf("[meera] Warning: failed to parse %s: %v", path, jsonErr)
		}
	} else {
		readErr = err
	}

	// Environment variable overrides (preferred for cloud hosting like Render)
	if envToken := os.Getenv("DISCORD_TOKEN"); envToken != "" {
		cfg.DiscordToken = envToken
	}
	if envPrefix := os.Getenv("PREFIX"); envPrefix != "" {
		cfg.Prefix = envPrefix
	}
	if envYtdlp := os.Getenv("YTDLP_PATH"); envYtdlp != "" {
		cfg.YtdlpPath = envYtdlp
	}
	if envFfmpeg := os.Getenv("FFMPEG_PATH"); envFfmpeg != "" {
		cfg.FfmpegPath = envFfmpeg
	}

	if cfg.DiscordToken == "" || cfg.DiscordToken == "YOUR_DISCORD_BOT_TOKEN" {
		log.Fatal("Discord token is not set. Set DISCORD_TOKEN environment variable or configure config.json.")
	}

	return cfg, readErr
}
