package youtube

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strings"
	"time"
)

// buildYtdlpArgs builds standard yt-dlp CLI arguments with automatic cookie and JS runtime support
func buildYtdlpArgs(baseArgs ...string) []string {
	args := []string{"--force-ipv4"}
	if cp := getCookiePath(); cp != "" {
		args = append(args, "--cookies", cp)
	}
	// If node or deno is available, enable JS runtime for YouTube signature solving
	if _, err := exec.LookPath("node"); err == nil {
		args = append(args, "--js-runtimes", "node:node")
	} else if _, err := exec.LookPath("deno"); err == nil {
		args = append(args, "--js-runtimes", "deno:deno")
	}
	return append(args, baseArgs...)
}

func getCookiePath() string {
	tmpPath := "/tmp/youtube_cookies.txt"

	// 1. If cookie string is provided via environment variable
	if cookiesText := os.Getenv("YOUTUBE_COOKIES"); strings.TrimSpace(cookiesText) != "" {
		_ = os.WriteFile(tmpPath, []byte(cookiesText), 0600)
		return tmpPath
	}

	// 2. Secret file or local file candidates
	candidates := []string{
		os.Getenv("COOKIES_PATH"),
		"/etc/secrets/cookies.txt",
		"/app/cookies.txt",
		"cookies.txt",
	}
	for _, p := range candidates {
		if p != "" {
			if data, err := os.ReadFile(p); err == nil && len(data) > 0 {
				// Copy to writable /tmp to avoid OSError [Errno 30] Read-only file system
				_ = os.WriteFile(tmpPath, data, 0600)
				return tmpPath
			}
		}
	}
	return ""
}

// SearchResult represents a single YouTube search result
type SearchResult struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Duration  string // formatted as "m:ss"
	Thumbnail string `json:"thumbnail"`
	URL       string // full youtube watch URL
	Uploader  string `json:"uploader"`
}

// ytdlpInfo is the raw JSON from yt-dlp --dump-json
type ytdlpInfo struct {
	ID         string  `json:"id"`
	Title      string  `json:"title"`
	Duration   float64 `json:"duration"`
	Thumbnail  string  `json:"thumbnail"`
	Uploader   string  `json:"uploader"`
	WebpageURL string  `json:"webpage_url"`
}

// NormalizeURL converts music.youtube.com to youtube.com
func NormalizeURL(url string) string {
	if strings.Contains(url, "music.youtube.com") {
		return strings.Replace(url, "music.youtube.com", "youtube.com", 1)
	}
	return url
}

// Search queries YouTube and returns up to maxResults results.
func Search(ytdlpPath, query string, maxResults int) ([]*SearchResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	searchQuery := fmt.Sprintf("ytsearch%d:%s", maxResults, query)
	args := buildYtdlpArgs(
		"--dump-json",
		"--no-playlist",
		"--flat-playlist",
		"--no-warnings",
		"--quiet",
		searchQuery,
	)

	cmd := exec.CommandContext(ctx, ytdlpPath, args...)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("failed to create stdout pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("failed to start yt-dlp search: %w", err)
	}

	var results []*SearchResult
	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}

		var info ytdlpInfo
		if err := json.Unmarshal([]byte(line), &info); err != nil {
			log.Printf("youtube: failed to parse search result: %v", err)
			continue
		}

		url := info.WebpageURL
		if url == "" && info.ID != "" {
			url = "https://www.youtube.com/watch?v=" + info.ID
		}

		results = append(results, &SearchResult{
			ID:        info.ID,
			Title:     info.Title,
			Duration:  formatDuration(info.Duration),
			Thumbnail: info.Thumbnail,
			URL:       url,
			Uploader:  info.Uploader,
		})
	}

	if err := cmd.Wait(); err != nil {
		if len(results) == 0 {
			return nil, fmt.Errorf("yt-dlp search failed: %w", err)
		}
	}

	return results, nil
}

// GetStreamURL extracts the best direct audio stream URL for a YouTube video URL.
func GetStreamURL(ytdlpPath, videoURL string) (*ytdlpInfo, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	normURL := NormalizeURL(videoURL)
	args := buildYtdlpArgs(
		"-f", "ba/b/best",
		"--get-url",
		"--no-playlist",
		"--no-warnings",
		normURL,
	)
	cmd := exec.CommandContext(ctx, ytdlpPath, args...)

	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		errStr := strings.TrimSpace(stderr.String())
		if errStr == "" {
			errStr = err.Error()
		}
		return nil, "", fmt.Errorf("%s", errStr)
	}

	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) == 0 || lines[0] == "" {
		return nil, "", fmt.Errorf("empty stream URL for %s", videoURL)
	}

	streamURL := strings.TrimSpace(lines[0])

	// Attempt to get metadata
	info, _ := GetInfo(ytdlpPath, normURL)
	return info, streamURL, nil
}

// GetInfo fetches metadata for a YouTube URL using yt-dlp --dump-json
func GetInfo(ytdlpPath, videoURL string) (*ytdlpInfo, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	normURL := NormalizeURL(videoURL)
	args := buildYtdlpArgs(
		"--dump-json",
		"--no-playlist",
		"--no-warnings",
		normURL,
	)
	cmd := exec.CommandContext(ctx, ytdlpPath, args...)

	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		errStr := strings.TrimSpace(stderr.String())
		if errStr == "" {
			errStr = err.Error()
		}
		return nil, fmt.Errorf("%s", errStr)
	}

	var info ytdlpInfo
	if err := json.Unmarshal(out, &info); err != nil {
		return nil, fmt.Errorf("failed to parse video info: %w", err)
	}

	return &info, nil
}

type ytdlpPlaylistEntry struct {
	ID            string  `json:"id"`
	Title         string  `json:"title"`
	Duration      float64 `json:"duration"`
	Thumbnail     string  `json:"thumbnail"`
	Uploader      string  `json:"uploader"`
	WebpageURL    string  `json:"webpage_url"`
	URL           string  `json:"url"`
	PlaylistTitle string  `json:"playlist_title"`
}

// GetPlaylist extracts up to maxTracks items from a YouTube playlist URL.
func GetPlaylist(ytdlpPath, playlistURL string, maxTracks int) ([]*SearchResult, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()

	normURL := NormalizeURL(playlistURL)
	itemsArg := fmt.Sprintf("1:%d", maxTracks)
	args := buildYtdlpArgs(
		"--flat-playlist",
		"--dump-json",
		"--playlist-items", itemsArg,
		"--no-warnings",
		normURL,
	)
	cmd := exec.CommandContext(ctx, ytdlpPath, args...)

	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, "", fmt.Errorf("failed to create stdout pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return nil, "", fmt.Errorf("failed to start playlist extraction: %w", err)
	}

	var results []*SearchResult
	playlistTitle := ""
	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}

		var entry ytdlpPlaylistEntry
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			continue
		}

		if playlistTitle == "" && entry.PlaylistTitle != "" {
			playlistTitle = entry.PlaylistTitle
		}

		url := entry.WebpageURL
		if url == "" {
			url = entry.URL
		}
		if url == "" && entry.ID != "" {
			url = "https://www.youtube.com/watch?v=" + entry.ID
		}

		results = append(results, &SearchResult{
			ID:        entry.ID,
			Title:     entry.Title,
			Duration:  formatDuration(entry.Duration),
			Thumbnail: entry.Thumbnail,
			URL:       url,
			Uploader:  entry.Uploader,
		})
	}

	_ = cmd.Wait()
	if len(results) == 0 {
		errStr := strings.TrimSpace(stderr.String())
		if errStr == "" {
			errStr = "no tracks found in playlist"
		}
		return nil, "", fmt.Errorf("%s", errStr)
	}

	return results, playlistTitle, nil
}

// formatDuration converts seconds to "m:ss" format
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
