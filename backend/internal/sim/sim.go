// Package sim drives a fleet of virtual delivery vans along Delhi roads and sends
// their GPS pings to the FleetPulse API, with realistic problems mixed in:
// traffic jams, breakdowns, detours and GPS dropouts.
package sim

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"math/rand"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/SanjayNalluri/fleetpulse/internal/fleet"
	"github.com/SanjayNalluri/fleetpulse/internal/geo"
)

// Config controls the simulation.
type Config struct {
	BaseURL  string        // e.g. http://localhost:8080
	APIKey   string        // sent as X-API-Key
	Vans     int           // number of vans
	Speedup  float64       // how much faster than real time vans move (3 = a 90-min round takes 30 min)
	Interval time.Duration // time between pings from one van
	Seed     int64
	// Incident rates per trip (0..1)
	JamRate, BreakdownRate, DetourRate, DropoutRate float64
}

// DefaultConfig returns the settings used for the live demo.
func DefaultConfig(baseURL string) Config {
	return Config{
		BaseURL: baseURL, Vans: 50, Speedup: 3, Interval: 2 * time.Second, Seed: 42,
		JamRate: 0.25, BreakdownRate: 0.08, DetourRate: 0.10, DropoutRate: 0.05,
	}
}

const (
	dwellAtStop  = 4 * time.Minute // simulated time spent handing over a parcel
	restAtDepot  = 30 * time.Second
	trafficLevel = 0.70 // planned speed = free-flow speed x this
)

// Runner runs the simulation.
type Runner struct {
	cfg    Config
	client *http.Client
	sent   atomic.Int64
	failed atomic.Int64
}

// New creates a Runner.
func New(cfg Config) *Runner {
	return &Runner{cfg: cfg, client: &http.Client{Timeout: 10 * time.Second}}
}

// Sent returns pings sent and failed so far.
func (r *Runner) Sent() (int64, int64) { return r.sent.Load(), r.failed.Load() }

// Run starts every van and blocks until ctx is cancelled.
func (r *Runner) Run(ctx context.Context) error {
	routes, err := LoadRoutes()
	if err != nil {
		return err
	}
	src := routes[0].Source
	log.Printf("simulator: %d vans on %d %s routes, %gx speed, ping every %s", r.cfg.Vans, len(routes), src, r.cfg.Speedup, r.cfg.Interval)
	done := make(chan struct{})
	for i := 0; i < r.cfg.Vans; i++ {
		rt := routes[i%len(routes)]
		id := rt.VehicleID
		if i >= len(routes) {
			id = fmt.Sprintf("%s-%d", rt.VehicleID, i/len(routes))
		}
		go func(i int, id string, rt Route) {
			// stagger start-up so all vans do not report in the same instant
			select {
			case <-time.After(time.Duration(i) * r.cfg.Interval / time.Duration(max(1, r.cfg.Vans))):
			case <-ctx.Done():
				return
			}
			r.van(ctx, id, rt, rand.New(rand.NewSource(r.cfg.Seed+int64(i)*7919)))
		}(i, id, rt)
	}
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				close(done)
				return
			case <-t.C:
				s, f := r.Sent()
				log.Printf("simulator: %d pings sent, %d failed", s, f)
			}
		}
	}()
	<-done
	return nil
}

type incident struct {
	jamAt, jamLen       float64 // metres along route where a jam starts, simulated seconds it lasts
	breakAt             float64
	breakFor            time.Duration
	detourAt, detourLen float64
	dropAt              float64
	dropFor             time.Duration
}

func (r *Runner) plan(rng *rand.Rand, total float64) incident {
	in := incident{jamAt: -1, breakAt: -1, detourAt: -1, dropAt: -1}
	if rng.Float64() < r.cfg.JamRate {
		in.jamAt = total * (0.2 + 0.5*rng.Float64())
		in.jamLen = (15 + 15*rng.Float64()) * 60
	}
	if rng.Float64() < r.cfg.BreakdownRate {
		in.breakAt = total * (0.2 + 0.6*rng.Float64())
		in.breakFor = time.Duration(4+3*rng.Float64()) * time.Minute
	}
	if rng.Float64() < r.cfg.DetourRate {
		in.detourAt = total * (0.15 + 0.6*rng.Float64())
		in.detourLen = 1800
	}
	if rng.Float64() < r.cfg.DropoutRate {
		in.dropAt = total * (0.1 + 0.8*rng.Float64())
		in.dropFor = 45 * time.Second
	}
	return in
}

func (r *Runner) van(ctx context.Context, id string, rt Route, rng *rand.Rand) {
	pl := geo.NewPolyline(rt.Path)
	total := pl.Length()
	stopAt := make([]float64, len(rt.Stops))
	for i, s := range rt.Stops {
		stopAt[i] = pl.Project(s.Point, -1, 0).Progress
	}
	free := total / math.Max(rt.DurationS, 1) // free-flow m/s
	free = math.Min(free, 11)                 // ~40 km/h cap for Delhi streets
	plannedSpeed := free * trafficLevel
	plannedSec := total/plannedSpeed + float64(len(rt.Stops))*dwellAtStop.Seconds()
	tick := time.NewTicker(r.cfg.Interval)
	defer tick.Stop()

	for trip := 1; ; trip++ {
		tripID := fmt.Sprintf("%s-T%d-%d", id, trip, time.Now().Unix())
		stops := make([]fleet.Stop, len(rt.Stops))
		for i, s := range rt.Stops {
			stops[i] = fleet.Stop{Name: s.Name, Point: s.Point}
		}
		body := map[string]any{
			"trip_id": tripID, "vehicle_id": id, "depot": rt.Depot, "route": rt.Path,
			"stops": stops, "planned_duration_sec": plannedSec / r.cfg.Speedup,
			"dwell_sec_per_stop": dwellAtStop.Seconds() / r.cfg.Speedup,
		}
		for r.post(ctx, "/api/trips", body) != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
		}

		driver := 0.88 + 0.17*rng.Float64()
		phase := rng.Float64() * 2 * math.Pi
		in := r.plan(rng, total)
		var (
			dist      float64
			nextStop  int
			dwellLeft float64 // simulated seconds
			jamLeft   = -1.0
			brokeTill time.Time
			dropTill  time.Time
			simT      float64
		)
		for dist < total {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			now := time.Now()
			dt := r.cfg.Interval.Seconds() * r.cfg.Speedup
			simT += dt
			speed := 0.0 // m/s, real-world speed reported by the van

			switch {
			case now.Before(brokeTill):
				// broken down: not moving
			case dwellLeft > 0:
				dwellLeft -= dt
			default:
				traffic := 1 + 0.2*math.Sin(2*math.Pi*simT/900+phase) + 0.1*(rng.Float64()-0.5)
				if in.jamAt >= 0 && dist >= in.jamAt && jamLeft < 0 {
					jamLeft = in.jamLen
					in.jamAt = -1
				}
				if jamLeft > 0 {
					traffic *= 0.22
					jamLeft -= dt
				}
				speed = plannedSpeed * driver * traffic
				dist = math.Min(total, dist+speed*dt)
				if in.breakAt >= 0 && dist >= in.breakAt {
					brokeTill = now.Add(in.breakFor)
					in.breakAt = -1
				}
				if in.dropAt >= 0 && dist >= in.dropAt {
					dropTill = now.Add(in.dropFor)
					in.dropAt = -1
				}
				if nextStop < len(stopAt) && dist >= stopAt[nextStop] {
					dist = stopAt[nextStop]
					dwellLeft = dwellAtStop.Seconds()
					nextStop++
				}
			}

			p, _ := pl.PointAt(dist)
			ahead, _ := pl.PointAt(dist + 25)
			heading := geo.Bearing(p, ahead)
			// detour: drift away from the planned road and come back
			if in.detourAt >= 0 && dist >= in.detourAt && dist <= in.detourAt+in.detourLen {
				off := 450 * math.Sin(math.Pi*(dist-in.detourAt)/in.detourLen)
				h := (heading + 90) * math.Pi / 180
				p = offset(p, off*math.Sin(h), off*math.Cos(h))
			}
			// a few metres of GPS noise
			p = offset(p, rng.NormFloat64()*6, rng.NormFloat64()*6)

			if now.Before(dropTill) {
				continue // GPS dropout: the van sends nothing
			}
			kmh := speed * 3.6
			if kmh > 0 {
				kmh = math.Max(0, kmh+rng.NormFloat64()*1.5)
			}
			r.sendPing(ctx, fleet.Ping{VehicleID: id, Lat: p.Lat, Lng: p.Lng, SpeedKmh: kmh, Heading: heading, Timestamp: now})
		}
		// back at the depot: rest, keep reporting, then start the next round
		end := pl.Points[len(pl.Points)-1]
		restTill := time.Now().Add(restAtDepot)
		for time.Now().Before(restTill) {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			r.sendPing(ctx, fleet.Ping{VehicleID: id, Lat: end.Lat, Lng: end.Lng, Timestamp: time.Now()})
		}
	}
}

func (r *Runner) sendPing(ctx context.Context, p fleet.Ping) {
	if err := r.post(ctx, "/api/pings", p); err != nil {
		if r.failed.Add(1)%100 == 1 {
			log.Printf("simulator: ping failed: %v", err)
		}
		return
	}
	r.sent.Add(1)
}

func (r *Runner) post(ctx context.Context, path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.cfg.BaseURL+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if r.cfg.APIKey != "" {
		req.Header.Set("X-API-Key", r.cfg.APIKey)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		var e map[string]string
		json.NewDecoder(resp.Body).Decode(&e)
		return fmt.Errorf("%s: %d %s", path, resp.StatusCode, e["error"])
	}
	return nil
}
