// Command simulator drives virtual vans and sends their GPS pings to a FleetPulse API.
//
//	go run ./cmd/simulator -url http://localhost:8080 -vans 50
package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"time"

	"github.com/SanjayNalluri/fleetpulse/internal/sim"
)

func main() {
	url := flag.String("url", "http://localhost:8080", "FleetPulse API base URL")
	vans := flag.Int("vans", 50, "number of vans")
	speedup := flag.Float64("speedup", 3, "simulation speed versus real time")
	interval := flag.Duration("interval", 2*time.Second, "time between pings from one van")
	seed := flag.Int64("seed", 42, "random seed")
	flag.Parse()

	cfg := sim.DefaultConfig(*url)
	cfg.Vans, cfg.Speedup, cfg.Interval, cfg.Seed = *vans, *speedup, *interval, *seed
	cfg.APIKey = os.Getenv("INGEST_KEY")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := sim.New(cfg).Run(ctx); err != nil {
		log.Fatal(err)
	}
}
