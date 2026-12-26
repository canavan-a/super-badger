package main

import (
	"context"
	"log"

	"github.com/joho/godotenv"

	"main/api"
	"main/config"
	"main/database"
	"main/metrics"
	"main/mullvad"
	"main/notify"
	"main/opencode"
	"main/static"
	"main/station"
)

func main() {
	// .env is optional: load it for local dev, fall back to the real
	// environment (systemd / nix) when it isn't present.
	_ = godotenv.Load()

	cfg := config.Load()

	db, err := database.Connect(cfg.DBPath)
	if err != nil {
		log.Fatalf("connect db: %v", err)
	}

	oc := opencode.NewClient(cfg.OpencodeBaseURL, cfg.OpencodePassword)
	broker := opencode.NewEventBroker(oc)
	svc := station.NewService(db, oc, broker)
	mv := mullvad.NewClient(cfg.MullvadBin)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go broker.Run(ctx)
	// Retries each station's leftover queued messages (failed sends, or
	// queued before a restart) — independent of any client being connected.
	go svc.RunQueue(ctx)

	hub := notify.NewHub()
	notifier := metrics.NotifierFunc(func(st database.Station, key, label string, decimals int, value float64, direction database.ThresholdDirection) {
		hub.Broadcast(notify.Msg{
			"type":          "datapoint_threshold",
			"station_id":    st.ID,
			"station_name":  st.Name,
			"station_color": st.Color,
			"key":           key,
			"label":         label,
			"decimals":      decimals,
			"value":         value,
			"direction":     direction,
		})
	})
	// Auto mode's "compacting" pings ride the same notification feed.
	svc.SetNotifier(func(m map[string]any) { hub.Broadcast(notify.Msg(m)) })
	go svc.RunAutoMode(ctx)
	go svc.RunAutoBackground(ctx, cfg.BackgroundAfter)

	mm := metrics.NewManager(db, notifier)
	mm.Start(ctx)

	if cfg.StaticDir != "" {
		go func() {
			log.Printf("serving web client on %s from %s", cfg.StaticListenAddr, cfg.StaticDir)
			if err := static.Serve(cfg.StaticListenAddr, cfg.StaticDir); err != nil {
				log.Fatalf("static server error: %v", err)
			}
		}()
	}

	router := api.NewRouter(svc, oc, mv, broker, db, mm, hub)
	log.Printf("super galleon server listening on %s, opencode at %s", cfg.ListenAddr, cfg.OpencodeBaseURL)
	if err := router.Run(cfg.ListenAddr); err != nil {
		log.Fatalf("server error: %v", err)
	}
}
