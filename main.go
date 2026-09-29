package main

import (
	"context"
	"flag"
	"log"
	"log/slog"
	"meera-bot/bot"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/disgoorg/disgo"
	disgobot "github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/godave/golibdave"
	"github.com/gorilla/websocket"
)

func main() {
	configPath := flag.String("config", "config.json", "Path to config file")
	flag.Parse()

	cfg, err := LoadConfig(*configPath)
	if err != nil {
		log.Printf("[meera] Notice: config file %q not found or failed (%v), using environment and defaults", *configPath, err)
	}
	log.Printf("[meera] Bot starting with prefix: %q", cfg.Prefix)

	// If PORT is defined (e.g. Render Web Service free tier), launch a lightweight HTTP health check server
	if port := os.Getenv("PORT"); port != "" {
		go func() {
			mux := http.NewServeMux()
			mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("meera bot is online"))
			})
			log.Printf("[meera] Web service health check listening on :%s", port)
			if err := http.ListenAndServe(":"+port, mux); err != nil {
				log.Printf("[meera] Health check server error: %v", err)
			}
		}()
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelDebug}))

	preferIPv4Dialer := &websocket.Dialer{
		Proxy:            http.ProxyFromEnvironment,
		HandshakeTimeout: 10 * time.Second,
		NetDialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			dialer := &net.Dialer{
				Timeout:   5 * time.Second,
				KeepAlive: 30 * time.Second,
			}
			// Prefer IPv4 because many Indian ISPs (Jio/Airtel) have broken IPv6 routes to Cloudflare Discord media endpoints
			conn, err := dialer.DialContext(ctx, "tcp4", addr)
			if err == nil {
				return conn, nil
			}
			return dialer.DialContext(ctx, network, addr)
		},
	}

	client, err := disgo.New(cfg.DiscordToken,
		disgobot.WithLogger(logger),
		disgobot.WithGatewayConfigOpts(
			gateway.WithDialer(preferIPv4Dialer),
			gateway.WithCompression(gateway.CompressionZlibStream),
			gateway.WithIntents(
				gateway.IntentGuilds,
				gateway.IntentGuildMessages,
				gateway.IntentMessageContent,
				gateway.IntentGuildVoiceStates,
			),
		),
		disgobot.WithCacheConfigOpts(
			cache.WithCaches(cache.FlagsAll),
		),
		disgobot.WithVoiceManagerConfigOpts(
			voice.WithLogger(logger),
			voice.WithDaveSessionLogger(logger),
			voice.WithDaveSessionCreateFunc(golibdave.NewSession),
			voice.WithConnConfigOpts(
				voice.WithConnGatewayConfigOpts(
					voice.WithGatewayDialer(preferIPv4Dialer),
				),
			),
		),
	)
	if err != nil {
		log.Fatalf("Failed to initialize Disgo client: %v", err)
	}

	bot.New(client, &bot.BotConfig{
		Prefix:                   cfg.Prefix,
		YtdlpPath:                cfg.YtdlpPath,
		FfmpegPath:               cfg.FfmpegPath,
		MaxQueueSize:             cfg.MaxQueueSize,
		DefaultVolume:            cfg.DefaultVolume,
		InactivityTimeoutMinutes: cfg.InactivityTimeoutMinutes,
	})

	client.AddEventListeners(disgobot.NewListenerFunc(func(e *events.Ready) {
		log.Printf("[meera] Online as %s — watching %d guild(s)", e.User.Tag(), len(e.Guilds))
		log.Printf("   Prefix: %q | DAVE E2EE: enabled", cfg.Prefix)
	}))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	log.Println("Connecting to Discord... (waiting for Ready event)")
	log.Println("Press Ctrl+C to stop.")

	if err := client.OpenGateway(ctx); err != nil {
		log.Fatalf("Failed to connect to Discord gateway: %v", err)
	}
	defer client.Close(context.Background())

	<-ctx.Done()

	log.Println("Shutting down Meera gracefully...")
	client.Close(context.Background())
	log.Println("Meera stopped.")
	os.Exit(0)
}
