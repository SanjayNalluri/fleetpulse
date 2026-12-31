// Command loadtest measures how many GPS pings per second the API can take.
// It sends pings at fixed target rates (open loop, so a slow server cannot hide
// its latency by slowing the client down) and reports throughput and latency.
//
//	go run ./cmd/loadtest -url http://localhost:8080 -rates 500,1000,2000,4000 -step 20s
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"math/rand"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type ping struct {
	VehicleID string    `json:"vehicle_id"`
	Lat       float64   `json:"lat"`
	Lng       float64   `json:"lng"`
	SpeedKmh  float64   `json:"speed_kmh"`
	Heading   float64   `json:"heading"`
	Timestamp time.Time `json:"ts"`
}

type result struct {
	Rate          int     `json:"target_per_sec"`
	Achieved      float64 `json:"achieved_per_sec"`
	Sent          int64   `json:"sent"`
	OK            int64   `json:"ok"`
	Errors        int64   `json:"errors"`
	Skipped       int64   `json:"skipped"`
	P50, P95, P99 float64
	Max           float64
}

func main() {
	url := flag.String("url", "http://localhost:8080", "API base URL")
	rates := flag.String("rates", "500,1000,2000,4000", "comma-separated target pings/second")
	step := flag.Duration("step", 20*time.Second, "duration of each rate step")
	vans := flag.Int("vans", 2000, "distinct vehicle ids")
	workers := flag.Int("workers", 256, "concurrent connections")
	out := flag.String("out", "", "optional markdown file for the results table")
	flag.Parse()

	client := &http.Client{
		Timeout:   10 * time.Second,
		Transport: &http.Transport{MaxIdleConns: *workers, MaxIdleConnsPerHost: *workers, IdleConnTimeout: 30 * time.Second},
	}
	key := os.Getenv("INGEST_KEY")

	// one position per van, nudged forward on every ping
	type van struct {
		mu       sync.Mutex
		lat, lng float64
	}
	fleet := make([]*van, *vans)
	for i := range fleet {
		fleet[i] = &van{lat: 28.50 + rand.Float64()*0.25, lng: 77.05 + rand.Float64()*0.25}
	}

	var results []result
	for _, rs := range strings.Split(*rates, ",") {
		rate, err := strconv.Atoi(strings.TrimSpace(rs))
		if err != nil || rate <= 0 {
			fmt.Fprintf(os.Stderr, "bad rate %q\n", rs)
			os.Exit(1)
		}
		jobs := make(chan int, *workers*4)
		var (
			ok, errs, sent, skipped atomic.Int64
			mu                      sync.Mutex
			lats                    []float64
			wg                      sync.WaitGroup
		)
		for w := 0; w < *workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				local := make([]float64, 0, 1024)
				for i := range jobs {
					v := fleet[i%len(fleet)]
					v.mu.Lock()
					v.lat += (rand.Float64() - 0.5) * 0.0004
					v.lng += (rand.Float64() - 0.5) * 0.0004
					p := ping{VehicleID: fmt.Sprintf("LT-%04d", i%len(fleet)), Lat: v.lat, Lng: v.lng, SpeedKmh: 20 + rand.Float64()*20, Timestamp: time.Now()}
					v.mu.Unlock()
					b, _ := json.Marshal(p)
					req, _ := http.NewRequest(http.MethodPost, *url+"/api/pings", bytes.NewReader(b))
					req.Header.Set("Content-Type", "application/json")
					if key != "" {
						req.Header.Set("X-API-Key", key)
					}
					t0 := time.Now()
					resp, err := client.Do(req)
					ms := float64(time.Since(t0).Microseconds()) / 1000
					if err != nil {
						errs.Add(1)
						continue
					}
					resp.Body.Close()
					if resp.StatusCode == http.StatusAccepted {
						ok.Add(1)
						local = append(local, ms)
					} else {
						errs.Add(1)
					}
				}
				mu.Lock()
				lats = append(lats, local...)
				mu.Unlock()
			}()
		}

		start := time.Now()
		interval := time.Second / time.Duration(rate)
		n := 0
		for time.Since(start) < *step {
			due := int(time.Since(start) / interval)
			for ; n < due; n++ {
				select {
				case jobs <- n:
					sent.Add(1)
				default:
					skipped.Add(1) // every worker busy: the client is the bottleneck at this rate
				}
			}
			time.Sleep(time.Millisecond)
		}
		close(jobs)
		wg.Wait()
		elapsed := time.Since(start).Seconds()

		sort.Float64s(lats)
		pct := func(p float64) float64 {
			if len(lats) == 0 {
				return 0
			}
			return lats[int(math.Min(float64(len(lats)-1), p*float64(len(lats))))]
		}
		r := result{
			Rate: rate, Achieved: float64(ok.Load()) / elapsed, Sent: sent.Load(), OK: ok.Load(),
			Errors: errs.Load(), Skipped: skipped.Load(), P50: pct(0.50), P95: pct(0.95), P99: pct(0.99),
		}
		if len(lats) > 0 {
			r.Max = lats[len(lats)-1]
		}
		results = append(results, r)
		fmt.Printf("target %5d/s  achieved %7.0f/s  ok %7d  errors %5d  skipped %6d  p50 %6.2f ms  p95 %6.2f ms  p99 %6.2f ms\n",
			r.Rate, r.Achieved, r.OK, r.Errors, r.Skipped, r.P50, r.P95, r.P99)
		time.Sleep(2 * time.Second)
	}

	if *out != "" {
		var b strings.Builder
		b.WriteString("| Target pings/s | Achieved pings/s | Success rate | p50 (ms) | p95 (ms) | p99 (ms) |\n|---:|---:|---:|---:|---:|---:|\n")
		for _, r := range results {
			total := r.OK + r.Errors + r.Skipped
			succ := 0.0
			if total > 0 {
				succ = 100 * float64(r.OK) / float64(total)
			}
			fmt.Fprintf(&b, "| %d | %.0f | %.2f%% | %.2f | %.2f | %.2f |\n", r.Rate, r.Achieved, succ, r.P50, r.P95, r.P99)
		}
		if err := os.WriteFile(*out, []byte(b.String()), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println("wrote", *out)
	}
}
