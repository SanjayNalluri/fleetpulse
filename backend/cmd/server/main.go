// Command server runs the FleetPulse API.
//
// Environment variables (all optional):
//
//	PORT             HTTP port (default 8080)
//	DATABASE_URL     PostgreSQL URL for trips, history and alerts (no history if empty)
//	REDIS_URL        Redis URL for live positions and radius search (memory if empty)
//	INGEST_KEY       if set, POST /api/pings and /api/trips need header X-API-Key
//	FRONTEND_ORIGIN  dashboard origin allowed by CORS and WebSocket (default *)
//	SIMULATE         number of simulated vans to run inside the server (default 0 = off)
//	SIM_SPEEDUP      simulation speed (default 3)
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/SanjayNalluri/fleetpulse/internal/api"
	"github.com/SanjayNalluri/fleetpulse/internal/db"
	"github.com/SanjayNalluri/fleetpulse/internal/fleet"
	"github.com/SanjayNalluri/fleetpulse/internal/sim"
	"github.com/SanjayNalluri/fleetpulse/internal/store"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	port := env("PORT", "8080")

	var live store.LiveStore = store.NewMemory()
	if url := os.Getenv("REDIS_URL"); url != "" {
		r, err := store.NewRedis(ctx, url)
		if err != nil {
			log.Fatalf("redis: %v", err)
		}
		live = r
	}
	defer live.Close()

	var database *db.DB
	if url := os.Getenv("DATABASE_URL"); url != "" {
		c, cancel := context.WithTimeout(ctx, 20*time.Second)
		d, err := db.Open(c, url)
		cancel()
		if err != nil {
			log.Fatalf("postgres: %v", err)
		}
		database = d
		defer d.Close()
	}

	srv := api.New(api.Options{
		IngestKey:   os.Getenv("INGEST_KEY"),
		AllowOrigin: env("FRONTEND_ORIGIN", "*"),
	}, fleet.DefaultConfig(), live, database)
	srv.Run(ctx)

	httpSrv := &http.Server{
		Addr:              ":" + port,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		log.Printf("FleetPulse API on :%s (live store: %s, database: %v)", port, live.Name(), database != nil)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()

	if n, _ := strconv.Atoi(os.Getenv("SIMULATE")); n > 0 {
		cfg := sim.DefaultConfig("http://127.0.0.1:" + port)
		cfg.Vans = n
		cfg.APIKey = os.Getenv("INGEST_KEY")
		if v, err := strconv.ParseFloat(os.Getenv("SIM_SPEEDUP"), 64); err == nil && v > 0 {
			cfg.Speedup = v
		}
		go func() {
			time.Sleep(time.Second)
			if err := sim.New(cfg).Run(ctx); err != nil {
				log.Printf("simulator: %v", err)
			}
		}()
	}

	<-ctx.Done()
	log.Println("shutting down")
	c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	httpSrv.Shutdown(c)
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
