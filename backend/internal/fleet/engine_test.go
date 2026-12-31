package fleet

import (
	"math"
	"testing"
	"time"

	"github.com/SanjayNalluri/fleetpulse/internal/geo"
)

// straight 10 km route north from (28.50, 77.20)
func testRoute() []geo.Point {
	pts := make([]geo.Point, 201)
	for i := range pts {
		pts[i] = geo.Point{Lat: 28.50 + float64(i)*0.00045, Lng: 77.20}
	}
	return pts
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time      { return c.t }
func (c *clock) add(d time.Duration) { c.t = c.t.Add(d) }

func setup(t *testing.T) (*Engine, *clock, *geo.Polyline, *[]AlertEvent) {
	t.Helper()
	var events []AlertEvent
	c := &clock{t: time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)}
	e := NewEngine(DefaultConfig(), func(ev AlertEvent) { events = append(events, ev) })
	e.SetClock(c.now)
	route := testRoute()
	trip := &Trip{
		TripID: "T1", VehicleID: "V1", Route: route,
		Stops:     []Stop{{Name: "Drop 1", Point: route[100]}},
		StartedAt: c.t, PlannedEnd: c.t.Add(30 * time.Minute), // 10 km in 30 min = 20 km/h
	}
	if err := e.StartTrip(trip); err != nil {
		t.Fatal(err)
	}
	return e, c, trip.Polyline(), &events
}

func ping(c *clock, p geo.Point, kmh float64) Ping {
	return Ping{VehicleID: "V1", Lat: p.Lat, Lng: p.Lng, SpeedKmh: kmh, Timestamp: c.t}
}

// drive at a steady speed for a duration, one ping every 2 s
func drive(e *Engine, c *clock, pl *geo.Polyline, from *float64, kmh float64, d time.Duration) Vehicle {
	var v Vehicle
	for el := time.Duration(0); el < d; el += 2 * time.Second {
		c.add(2 * time.Second)
		*from += kmh / 3.6 * 2
		p, _ := pl.PointAt(*from)
		v = e.Ingest(ping(c, p, kmh))
	}
	return v
}

func TestOnTimeTrip(t *testing.T) {
	e, c, pl, events := setup(t)
	dist := 0.0
	v := drive(e, c, pl, &dist, 22, 10*time.Minute)
	if v.Status != StatusOnTime {
		t.Fatalf("status %s, delay %.1f", v.Status, v.DelayMin)
	}
	if v.ProgressPct < 30 || v.ProgressPct > 45 {
		t.Fatalf("progress %.1f%%", v.ProgressPct)
	}
	if len(*events) != 0 {
		t.Fatalf("unexpected alerts: %+v", *events)
	}
}

func TestDelayPredictedFromSlowPace(t *testing.T) {
	e, c, pl, events := setup(t)
	dist := 0.0
	v := drive(e, c, pl, &dist, 8, 15*time.Minute) // far slower than the 20 km/h plan
	if v.Status != StatusDelayed || v.DelayMin < 5 {
		t.Fatalf("status %s, delay %.1f min", v.Status, v.DelayMin)
	}
	if len(*events) == 0 || (*events)[0].Alert.Type != AlertDelayed {
		t.Fatalf("expected a delayed alert, got %+v", *events)
	}
}

func TestIdleAfterThreshold(t *testing.T) {
	e, c, pl, _ := setup(t)
	dist := 0.0
	drive(e, c, pl, &dist, 22, 2*time.Minute)
	p, _ := pl.PointAt(dist)
	var v Vehicle
	for i := 0; i < 100; i++ { // 200 s stationary
		c.add(2 * time.Second)
		v = e.Ingest(ping(c, p, 0))
	}
	if v.Status != StatusIdle {
		t.Fatalf("status %s after %.0f s stationary", v.Status, v.IdleSec)
	}
	// moving again resolves the idle alert
	v = drive(e, c, pl, &dist, 22, 10*time.Second)
	if v.Status == StatusIdle {
		t.Fatal("still idle after moving")
	}
	for _, a := range e.RecentAlerts(10) {
		if a.Type == AlertIdle && a.ResolvedAt == nil {
			t.Fatal("idle alert not resolved")
		}
	}
}

func TestOffRouteNeedsTwoPings(t *testing.T) {
	e, c, pl, _ := setup(t)
	dist := 0.0
	drive(e, c, pl, &dist, 22, time.Minute)
	p, _ := pl.PointAt(dist)
	east := geo.Point{Lat: p.Lat, Lng: p.Lng + 400/(111320*math.Cos(p.Lat*math.Pi/180))}
	c.add(2 * time.Second)
	if v := e.Ingest(ping(c, east, 22)); v.Status == StatusOffRoute {
		t.Fatal("one GPS jump should not raise off-route")
	}
	c.add(2 * time.Second)
	v := e.Ingest(ping(c, east, 22))
	if v.Status != StatusOffRoute || v.OffRouteM < 350 {
		t.Fatalf("status %s, off by %.0f m", v.Status, v.OffRouteM)
	}
	// back on the road
	v = drive(e, c, pl, &dist, 22, 6*time.Second)
	if v.Status == StatusOffRoute {
		t.Fatal("still off route after returning")
	}
}

func TestOfflineSweepAndCompletion(t *testing.T) {
	e, c, pl, _ := setup(t)
	dist := 0.0
	drive(e, c, pl, &dist, 22, time.Minute)
	c.add(45 * time.Second)
	e.Sweep()
	if v := e.Vehicles()[0]; v.Status != StatusOffline {
		t.Fatalf("status %s, want offline", v.Status)
	}
	end := pl.Points[len(pl.Points)-1]
	c.add(2 * time.Second)
	v := e.Ingest(ping(c, end, 5))
	// jumped far ahead: matched by the full-route search, trip completes
	if v.Status != StatusCompleted || v.StopsDone != 1 {
		t.Fatalf("status %s, stops %d/%d", v.Status, v.StopsDone, v.StopsTotal)
	}
	if s := e.Summary(); s.OpenAlerts[AlertOffline] != 0 {
		t.Fatalf("offline alert still open: %+v", s.OpenAlerts)
	}
}

func TestChangedOnlyReturnsUpdatedVehicles(t *testing.T) {
	e, c, pl, _ := setup(t)
	_, ver := e.Changed(0)
	p, _ := pl.PointAt(10)
	e.Ingest(Ping{VehicleID: "V2", Lat: p.Lat, Lng: p.Lng, Timestamp: c.t})
	ch, _ := e.Changed(ver)
	if len(ch) != 1 || ch[0].VehicleID != "V2" {
		t.Fatalf("changed = %+v", ch)
	}
}

func TestEarlyStopsDoNotLookLikeDelay(t *testing.T) {
	c := &clock{t: time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)}
	e := NewEngine(DefaultConfig(), nil)
	e.SetClock(c.now)
	route := testRoute() // 10 km
	trip := &Trip{
		TripID: "T2", VehicleID: "V1", Route: route, DwellSec: 120,
		Stops:     []Stop{{Point: route[10]}, {Point: route[25]}, {Point: route[38]}},
		StartedAt: c.t, PlannedEnd: c.t.Add(30*time.Minute + 6*time.Minute), // 30 min driving + 3 stops x 2 min
	}
	if err := e.StartTrip(trip); err != nil {
		t.Fatal(err)
	}
	pl := trip.Polyline()
	dist := 0.0
	var v Vehicle
	for _, stop := range []float64{pl.Cum[10], pl.Cum[25], pl.Cum[38]} {
		for dist < stop {
			c.add(2 * time.Second)
			dist = math.Min(stop, dist+20/3.6*2)
			p, _ := pl.PointAt(dist)
			v = e.Ingest(ping(c, p, 20))
		}
		for i := 0; i < 60; i++ { // 2 minutes at the stop
			c.add(2 * time.Second)
			p, _ := pl.PointAt(dist)
			v = e.Ingest(ping(c, p, 0))
		}
	}
	if v.Status == StatusDelayed || v.DelayMin > 2 {
		t.Fatalf("van keeping to plan shown %.1f min late (%s)", v.DelayMin, v.Status)
	}
}
