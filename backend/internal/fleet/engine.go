package fleet

import (
	"fmt"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/SanjayNalluri/fleetpulse/internal/geo"
)

// Config holds the alert thresholds.
type Config struct {
	IdleAfter     time.Duration // speed below IdleSpeedKmh for this long -> idle
	IdleSpeedKmh  float64
	DelayAfter    time.Duration // predicted arrival later than plan by this much -> delayed
	OffRouteM     float64       // further than this from the planned route -> off route
	OffRoutePings int           // consecutive pings needed, to ignore single GPS jumps
	OfflineAfter  time.Duration // no ping for this long -> offline
	RecentAlerts  int           // alerts kept in memory for the dashboard
}

// DefaultConfig returns sensible thresholds for city deliveries.
func DefaultConfig() Config {
	return Config{
		IdleAfter:     3 * time.Minute,
		IdleSpeedKmh:  3,
		DelayAfter:    5 * time.Minute,
		OffRouteM:     200,
		OffRoutePings: 2,
		OfflineAfter:  30 * time.Second,
		RecentAlerts:  200,
	}
}

// AlertEvent is emitted when an alert is raised or resolved.
type AlertEvent struct {
	Alert    Alert
	Resolved bool
}

type vstate struct {
	v         Vehicle
	trip      *Trip
	seg       int
	progress  float64
	idleSince time.Time
	offPings  int
	open      map[AlertType]*Alert
}

// Engine keeps the live state of the fleet and evaluates alert rules on every ping.
type Engine struct {
	cfg      Config
	mu       sync.RWMutex
	vehicles map[string]*vstate
	recent   []Alert
	version  uint64
	nextID   int64
	onAlert  func(AlertEvent)
	now      func() time.Time
}

// NewEngine creates an Engine. onAlert may be nil.
func NewEngine(cfg Config, onAlert func(AlertEvent)) *Engine {
	return &Engine{
		cfg:      cfg,
		vehicles: make(map[string]*vstate),
		nextID:   time.Now().UnixMicro(),
		onAlert:  onAlert,
		now:      time.Now,
	}
}

// SetClock replaces the clock (used in tests).
func (e *Engine) SetClock(now func() time.Time) { e.now = now }

func (e *Engine) get(id string) *vstate {
	s, ok := e.vehicles[id]
	if !ok {
		s = &vstate{v: Vehicle{VehicleID: id, Status: StatusNoTrip}, seg: -1, open: map[AlertType]*Alert{}}
		e.vehicles[id] = s
	}
	return s
}

// StartTrip assigns a planned route to a vehicle. Open alerts from its previous trip are closed.
func (e *Engine) StartTrip(t *Trip) error {
	if len(t.Route) < 2 {
		return fmt.Errorf("route needs at least 2 points")
	}
	pl := t.Polyline()
	t.DistanceM = pl.Length()
	for i := range t.Stops {
		t.Stops[i].Progress = pl.Project(t.Stops[i].Point, -1, 0).Progress
	}
	sort.Slice(t.Stops, func(i, j int) bool { return t.Stops[i].Progress < t.Stops[j].Progress })

	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.get(t.VehicleID)
	now := e.now()
	for typ := range s.open {
		e.resolve(s, typ, now)
	}
	s.trip = t
	s.seg = 0
	s.progress = 0
	s.offPings = 0
	s.idleSince = time.Time{}
	s.v.TripID = t.TripID
	s.v.Depot = t.Depot
	s.v.PlannedEnd = t.PlannedEnd
	s.v.StopsTotal = len(t.Stops)
	s.v.StopsDone = 0
	s.v.ProgressPct = 0
	s.v.RemainingKm = t.DistanceM / 1000
	s.v.ETA = t.PlannedEnd
	s.v.DelayMin = 0
	s.v.Status = StatusOnTime
	if s.v.Lat == 0 && s.v.Lng == 0 {
		s.v.Lat, s.v.Lng = t.Route[0].Lat, t.Route[0].Lng
	}
	e.version++
	s.v.Version = e.version
	return nil
}

// Trip returns the current trip of a vehicle.
func (e *Engine) Trip(vehicleID string) (*Trip, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	s, ok := e.vehicles[vehicleID]
	if !ok || s.trip == nil {
		return nil, false
	}
	return s.trip, true
}

// Ingest applies one GPS ping and returns the vehicle's new state.
func (e *Engine) Ingest(p Ping) Vehicle {
	if p.Timestamp.IsZero() {
		p.Timestamp = e.now()
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.get(p.VehicleID)
	ts := p.Timestamp
	s.v.Lat, s.v.Lng = p.Lat, p.Lng
	s.v.SpeedKmh = p.SpeedKmh
	s.v.Heading = p.Heading
	s.v.LastSeen = ts
	e.resolve(s, AlertOffline, ts)

	// idle timer
	if p.SpeedKmh < e.cfg.IdleSpeedKmh {
		if s.idleSince.IsZero() {
			s.idleSince = ts
		}
		s.v.IdleSec = ts.Sub(s.idleSince).Seconds()
	} else {
		s.idleSince = time.Time{}
		s.v.IdleSec = 0
	}
	idle := !s.idleSince.IsZero() && ts.Sub(s.idleSince) >= e.cfg.IdleAfter

	if s.trip == nil {
		s.v.Status = StatusNoTrip
		if idle {
			e.raise(s, AlertIdle, ts, fmt.Sprintf("Stationary for %.0f min", s.v.IdleSec/60))
		} else {
			e.resolve(s, AlertIdle, ts)
		}
		e.version++
		s.v.Version = e.version
		return s.v
	}

	t := s.trip
	pl := t.Polyline()
	q := geo.Point{Lat: p.Lat, Lng: p.Lng}
	m := pl.Project(q, s.seg, 40)
	if m.CrossTrack > e.cfg.OffRouteM {
		// lost the local window (e.g. after a detour): try the whole route,
		// but never jump far backwards
		full := pl.Project(q, -1, 0)
		if full.CrossTrack <= e.cfg.OffRouteM && full.Progress >= s.progress-500 {
			m = full
		}
	}
	s.v.OffRouteM = m.CrossTrack
	offRoute := false
	_, wasOff := s.open[AlertOffRoute]
	if m.CrossTrack > e.cfg.OffRouteM || (wasOff && m.CrossTrack > 0.6*e.cfg.OffRouteM) {
		// hysteresis: once off route, the van must come well back onto the road to clear
		s.offPings++
		offRoute = wasOff || s.offPings >= e.cfg.OffRoutePings
	} else {
		s.offPings = 0
		s.seg = m.Segment
		if m.Progress > s.progress {
			s.progress = m.Progress
		}
	}

	total := t.DistanceM
	remaining := math.Max(0, total-s.progress)
	s.v.ProgressPct = 100 * s.progress / math.Max(total, 1)
	s.v.RemainingKm = remaining / 1000
	done := 0
	for _, st := range t.Stops {
		if st.Progress <= s.progress+30 {
			done++
		}
	}
	s.v.StopsDone = done

	if remaining < 40 {
		s.v.Status = StatusCompleted
		s.v.ETA = ts
		s.v.DelayMin = math.Max(0, ts.Sub(t.PlannedEnd).Minutes())
		for typ := range s.open {
			e.resolve(s, typ, ts)
		}
		e.version++
		s.v.Version = e.version
		return s.v
	}

	// Stop-aware ETA: time left = distance left / driving pace + time at the stops still to come.
	// The driving pace blends the planned pace with the pace the van has actually achieved
	// between stops, trusting the observed pace more as the trip goes on. Separating driving
	// from stop time matters: a van that has just done three quick drops near the depot is
	// not slow, it has simply used its stop time early.
	planned := t.PlannedEnd.Sub(t.StartedAt).Seconds()
	stopTime := t.DwellSec * float64(len(t.Stops))
	plannedDrive := math.Max(planned-stopTime, 0.2*planned)
	plannedPace := total / math.Max(plannedDrive, 1) // m/s while driving
	elapsed := ts.Sub(t.StartedAt).Seconds()
	driven := math.Max(1, elapsed-t.DwellSec*float64(done))
	pace := plannedPace
	if elapsed > 0 {
		observed := s.progress / driven
		w := math.Min(1, elapsed/(0.25*planned))
		pace = w*observed + (1-w)*plannedPace
	}
	pace = math.Max(pace, 0.2*plannedPace)
	left := remaining/pace + t.DwellSec*float64(len(t.Stops)-done)
	eta := ts.Add(time.Duration(left * float64(time.Second)))
	if idle {
		// a stopped van will not move until it restarts: push the ETA by the time lost so far
		eta = eta.Add(ts.Sub(s.idleSince))
	}
	s.v.ETA = eta
	s.v.DelayMin = eta.Sub(t.PlannedEnd).Minutes()

	delayThreshold := e.cfg.DelayAfter.Minutes()
	delayed := s.v.DelayMin > delayThreshold
	if _, wasDelayed := s.open[AlertDelayed]; wasDelayed && s.v.DelayMin > 0.6*delayThreshold {
		delayed = true // hysteresis: avoid flapping around the threshold
	}

	if offRoute {
		e.raise(s, AlertOffRoute, ts, fmt.Sprintf("%.0f m off the planned route", m.CrossTrack))
	} else {
		e.resolve(s, AlertOffRoute, ts)
	}
	if idle {
		e.raise(s, AlertIdle, ts, fmt.Sprintf("Stationary for %.0f min", s.v.IdleSec/60))
	} else {
		e.resolve(s, AlertIdle, ts)
	}
	if delayed {
		e.raise(s, AlertDelayed, ts, fmt.Sprintf("Predicted %.0f min late", s.v.DelayMin))
	} else {
		e.resolve(s, AlertDelayed, ts)
	}

	switch {
	case offRoute:
		s.v.Status = StatusOffRoute
	case idle:
		s.v.Status = StatusIdle
	case delayed:
		s.v.Status = StatusDelayed
	default:
		s.v.Status = StatusOnTime
	}
	e.version++
	s.v.Version = e.version
	return s.v
}

// Sweep marks vehicles that stopped sending pings as offline. Call it every few seconds.
func (e *Engine) Sweep() {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.now()
	for id, s := range e.vehicles {
		silent := now.Sub(s.v.LastSeen)
		// vehicles with no trip that stopped reporting (e.g. load-test traffic) are forgotten
		if s.trip == nil && !s.v.LastSeen.IsZero() && silent > 2*time.Minute {
			for typ := range s.open {
				e.resolve(s, typ, now)
			}
			delete(e.vehicles, id)
			e.version++
			continue
		}
		if s.trip == nil || s.v.Status == StatusOffline || s.v.Status == StatusCompleted || s.v.LastSeen.IsZero() {
			continue
		}
		if silent > e.cfg.OfflineAfter {
			s.v.Status = StatusOffline
			e.raise(s, AlertOffline, now, fmt.Sprintf("No GPS signal for %.0f s", now.Sub(s.v.LastSeen).Seconds()))
			e.version++
			s.v.Version = e.version
		}
	}
}

func (e *Engine) raise(s *vstate, typ AlertType, ts time.Time, msg string) {
	if a, ok := s.open[typ]; ok {
		if a.Message != msg { // keep the message current, but it is the same alert
			a.Message = msg
			for i := len(e.recent) - 1; i >= 0; i-- {
				if e.recent[i].ID == a.ID {
					e.recent[i].Message = msg
					break
				}
			}
		}
		return
	}
	e.nextID++
	a := &Alert{
		ID: e.nextID, VehicleID: s.v.VehicleID, TripID: s.v.TripID, Type: typ,
		Message: msg, Lat: s.v.Lat, Lng: s.v.Lng, RaisedAt: ts,
	}
	s.open[typ] = a
	e.remember(*a)
	if e.onAlert != nil {
		e.onAlert(AlertEvent{Alert: *a})
	}
}

func (e *Engine) resolve(s *vstate, typ AlertType, ts time.Time) {
	a, ok := s.open[typ]
	if !ok {
		return
	}
	delete(s.open, typ)
	t := ts
	a.ResolvedAt = &t
	for i := range e.recent {
		if e.recent[i].ID == a.ID {
			e.recent[i].ResolvedAt = &t
		}
	}
	if e.onAlert != nil {
		e.onAlert(AlertEvent{Alert: *a, Resolved: true})
	}
}

func (e *Engine) remember(a Alert) {
	e.recent = append(e.recent, a)
	if over := len(e.recent) - e.cfg.RecentAlerts; over > 0 {
		e.recent = e.recent[over:]
	}
}

// Vehicles returns a snapshot of all vehicles.
func (e *Engine) Vehicles() []Vehicle {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make([]Vehicle, 0, len(e.vehicles))
	for _, s := range e.vehicles {
		out = append(out, s.v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].VehicleID < out[j].VehicleID })
	return out
}

// Changed returns vehicles updated after the given version, and the current version.
func (e *Engine) Changed(since uint64) ([]Vehicle, uint64) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	var out []Vehicle
	for _, s := range e.vehicles {
		if s.v.Version > since {
			out = append(out, s.v)
		}
	}
	return out, e.version
}

// RecentAlerts returns the latest alerts, newest first.
func (e *Engine) RecentAlerts(limit int) []Alert {
	e.mu.RLock()
	defer e.mu.RUnlock()
	n := len(e.recent)
	if limit <= 0 || limit > n {
		limit = n
	}
	out := make([]Alert, 0, limit)
	for i := n - 1; i >= n-limit; i-- {
		out = append(out, e.recent[i])
	}
	return out
}

// Summary counts vehicles by status and open alerts by type.
type Summary struct {
	Vehicles   int               `json:"vehicles"`
	ByStatus   map[Status]int    `json:"by_status"`
	OpenAlerts map[AlertType]int `json:"open_alerts"`
	OnTimePct  float64           `json:"on_time_pct"`
	AvgDelay   float64           `json:"avg_delay_min"`
}

// Summary returns fleet-wide counts.
func (e *Engine) Summary() Summary {
	e.mu.RLock()
	defer e.mu.RUnlock()
	sum := Summary{ByStatus: map[Status]int{}, OpenAlerts: map[AlertType]int{}}
	active, onTime := 0, 0
	delaySum := 0.0
	for _, s := range e.vehicles {
		sum.Vehicles++
		sum.ByStatus[s.v.Status]++
		for typ := range s.open {
			sum.OpenAlerts[typ]++
		}
		if s.trip != nil && s.v.Status != StatusOffline {
			active++
			if s.v.DelayMin <= e.cfg.DelayAfter.Minutes() {
				onTime++
			}
			delaySum += math.Max(0, s.v.DelayMin)
		}
	}
	if active > 0 {
		sum.OnTimePct = 100 * float64(onTime) / float64(active)
		sum.AvgDelay = delaySum / float64(active)
	}
	return sum
}
