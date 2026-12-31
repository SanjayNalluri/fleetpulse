// Package api is the HTTP and WebSocket server of FleetPulse.
package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SanjayNalluri/fleetpulse/internal/db"
	"github.com/SanjayNalluri/fleetpulse/internal/fleet"
	"github.com/SanjayNalluri/fleetpulse/internal/geo"
	"github.com/SanjayNalluri/fleetpulse/internal/store"
)

// Options configures the server.
type Options struct {
	IngestKey      string        // if set, POST requests need header X-API-Key
	AllowOrigin    string        // CORS / WebSocket origin of the dashboard
	BroadcastEvery time.Duration // how often dashboards get an update
	PersistEvery   time.Duration // how often positions are written to Postgres
	Retention      time.Duration // how long history is kept
	DelayAfter     time.Duration
}

// Server wires the engine, stores, hub and HTTP routes together.
type Server struct {
	opt     Options
	engine  *fleet.Engine
	live    store.LiveStore
	db      *db.DB // may be nil
	hub     *Hub
	metrics *Metrics

	alertMu  sync.Mutex
	pending  []fleet.AlertEvent // alerts not yet broadcast
	alertsDB chan fleet.Alert

	finished sync.Map // trip ids already recorded as finished
}

// New creates a Server. Pass a nil database to run without history.
func New(opt Options, cfg fleet.Config, live store.LiveStore, database *db.DB) *Server {
	if opt.AllowOrigin == "" {
		opt.AllowOrigin = "*"
	}
	if opt.BroadcastEvery == 0 {
		opt.BroadcastEvery = time.Second
	}
	if opt.PersistEvery == 0 {
		opt.PersistEvery = 10 * time.Second
	}
	if opt.Retention == 0 {
		opt.Retention = 24 * time.Hour
	}
	opt.DelayAfter = cfg.DelayAfter
	s := &Server{
		opt:      opt,
		live:     live,
		db:       database,
		hub:      NewHub(opt.AllowOrigin),
		metrics:  NewMetrics(20000),
		alertsDB: make(chan fleet.Alert, 5000),
	}
	s.engine = fleet.NewEngine(cfg, s.onAlert)
	return s
}

// Engine exposes the fleet engine (used by tests).
func (s *Server) Engine() *fleet.Engine { return s.engine }

func (s *Server) onAlert(ev fleet.AlertEvent) {
	s.alertMu.Lock()
	s.pending = append(s.pending, ev)
	s.alertMu.Unlock()
	if s.db != nil {
		select {
		case s.alertsDB <- ev.Alert:
		default: // never block ingest on the database
		}
	}
}

// Handler returns the HTTP routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]string{"status": "ok"}) })
	mux.HandleFunc("POST /api/pings", s.auth(s.handlePings))
	mux.HandleFunc("POST /api/trips", s.auth(s.handleStartTrip))
	mux.HandleFunc("GET /api/vehicles", s.handleVehicles)
	mux.HandleFunc("GET /api/vehicles/near", s.handleNear)
	mux.HandleFunc("GET /api/vehicles/{id}/trip", s.handleTrip)
	mux.HandleFunc("GET /api/vehicles/{id}/history", s.handleHistory)
	mux.HandleFunc("GET /api/alerts", s.handleAlerts)
	mux.HandleFunc("GET /api/stats", s.handleStats)
	mux.HandleFunc("GET /api/report", s.handleReport)
	mux.HandleFunc("GET /ws", s.handleWS)
	return s.cors(mux)
}

// Run starts the background loops: broadcast, persistence, offline sweep, pruning.
func (s *Server) Run(ctx context.Context) {
	go s.broadcastLoop(ctx)
	go s.liveStoreLoop(ctx)
	go s.sweepLoop(ctx)
	if s.db != nil {
		go s.positionsLoop(ctx)
		go s.alertsLoop(ctx)
		go s.pruneLoop(ctx)
	}
}

// ---------- middleware ----------

func (s *Server) cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", s.opt.AllowOrigin)
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-API-Key")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.opt.IngestKey != "" {
			got := r.Header.Get("X-API-Key")
			if subtle.ConstantTimeCompare([]byte(got), []byte(s.opt.IngestKey)) != 1 {
				writeErr(w, http.StatusUnauthorized, "missing or wrong X-API-Key")
				return
			}
		}
		next(w, r)
	}
}

// ---------- ingest ----------

func validPing(p fleet.Ping) error {
	switch {
	case p.VehicleID == "" || len(p.VehicleID) > 64:
		return errors.New("vehicle_id is required (max 64 chars)")
	case p.Lat < -90 || p.Lat > 90 || p.Lng < -180 || p.Lng > 180 || (p.Lat == 0 && p.Lng == 0):
		return errors.New("lat/lng out of range")
	case p.SpeedKmh < 0 || p.SpeedKmh > 250 || math.IsNaN(p.SpeedKmh):
		return errors.New("speed_kmh must be between 0 and 250")
	case !p.Timestamp.IsZero() && time.Since(p.Timestamp) > 10*time.Minute:
		return errors.New("ping is more than 10 minutes old")
	}
	return nil
}

// handlePings accepts one ping object or an array of pings.
func (s *Server) handlePings(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "cannot read body")
		return
	}
	var pings []fleet.Ping
	trimmed := strings.TrimSpace(string(body))
	if strings.HasPrefix(trimmed, "[") {
		err = json.Unmarshal(body, &pings)
	} else {
		var p fleet.Ping
		err = json.Unmarshal(body, &p)
		pings = []fleet.Ping{p}
	}
	if err != nil {
		s.metrics.Reject()
		writeErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	if len(pings) == 0 || len(pings) > 1000 {
		s.metrics.Reject()
		writeErr(w, http.StatusBadRequest, "send between 1 and 1000 pings")
		return
	}
	for i, p := range pings {
		if err := validPing(p); err != nil {
			s.metrics.Reject()
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("ping %d: %v", i, err))
			return
		}
	}
	for _, p := range pings {
		s.engine.Ingest(p)
	}
	s.metrics.Observe(len(pings), time.Since(start))
	writeJSON(w, http.StatusAccepted, map[string]int{"accepted": len(pings)})
}

type startTripReq struct {
	TripID             string       `json:"trip_id"`
	VehicleID          string       `json:"vehicle_id"`
	Depot              string       `json:"depot"`
	Route              []geo.Point  `json:"route"`
	Stops              []fleet.Stop `json:"stops"`
	PlannedDurationSec float64      `json:"planned_duration_sec"`
	DwellSecPerStop    float64      `json:"dwell_sec_per_stop"`
}

func (s *Server) handleStartTrip(w http.ResponseWriter, r *http.Request) {
	var req startTripReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	if req.VehicleID == "" || len(req.Route) < 2 || req.PlannedDurationSec <= 0 {
		writeErr(w, http.StatusBadRequest, "vehicle_id, route (2+ points) and planned_duration_sec are required")
		return
	}
	if req.TripID == "" {
		req.TripID = fmt.Sprintf("%s-%d", req.VehicleID, time.Now().Unix())
	}
	now := time.Now()
	t := &fleet.Trip{
		TripID: req.TripID, VehicleID: req.VehicleID, Depot: req.Depot,
		Route: req.Route, Stops: req.Stops, StartedAt: now, DwellSec: math.Max(0, req.DwellSecPerStop),
		PlannedEnd: now.Add(time.Duration(req.PlannedDurationSec * float64(time.Second))),
	}
	if err := s.engine.StartTrip(t); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.db != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if err := s.db.SaveTrip(ctx, t); err != nil {
			log.Printf("save trip: %v", err)
		}
	}
	writeJSON(w, http.StatusCreated, map[string]any{"trip_id": t.TripID, "distance_km": t.DistanceM / 1000, "planned_end": t.PlannedEnd})
}

// ---------- queries ----------

func (s *Server) handleVehicles(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	vs := s.engine.Vehicles()
	if status != "" {
		out := vs[:0]
		for _, v := range vs {
			if string(v.Status) == status {
				out = append(out, v)
			}
		}
		vs = out
	}
	writeJSON(w, 200, vs)
}

// handleNear answers "which vans are closest to this customer?" using the live store
// (a Redis GEOSEARCH in production).
func (s *Server) handleNear(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	lat, err1 := strconv.ParseFloat(q.Get("lat"), 64)
	lng, err2 := strconv.ParseFloat(q.Get("lng"), 64)
	if err1 != nil || err2 != nil {
		writeErr(w, http.StatusBadRequest, "lat and lng are required")
		return
	}
	km := 5.0
	if v, err := strconv.ParseFloat(q.Get("km"), 64); err == nil && v > 0 && v <= 50 {
		km = v
	}
	limit := 5
	if v, err := strconv.Atoi(q.Get("limit")); err == nil && v > 0 && v <= 50 {
		limit = v
	}
	res, err := s.live.Near(r.Context(), lat, lng, km, limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	type out struct {
		store.Nearby
		Status   fleet.Status `json:"status"`
		SpeedKmh float64      `json:"speed_kmh"`
		Lat      float64      `json:"lat"`
		Lng      float64      `json:"lng"`
	}
	byID := map[string]fleet.Vehicle{}
	for _, v := range s.engine.Vehicles() {
		byID[v.VehicleID] = v
	}
	list := make([]out, 0, len(res))
	for _, n := range res {
		v, ok := byID[n.VehicleID]
		if !ok {
			continue // stale entry in the live store
		}
		list = append(list, out{Nearby: n, Status: v.Status, SpeedKmh: v.SpeedKmh, Lat: v.Lat, Lng: v.Lng})
	}
	writeJSON(w, 200, map[string]any{"store": s.live.Name(), "results": list})
}

func (s *Server) handleTrip(w http.ResponseWriter, r *http.Request) {
	t, ok := s.engine.Trip(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "no active trip for this vehicle")
		return
	}
	writeJSON(w, 200, t)
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeJSON(w, 200, []db.Trail{})
		return
	}
	mins := 30
	if v, err := strconv.Atoi(r.URL.Query().Get("minutes")); err == nil && v > 0 && v <= 1440 {
		mins = v
	}
	trail, err := s.db.History(r.Context(), r.PathValue("id"), mins)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if trail == nil {
		trail = []db.Trail{}
	}
	writeJSON(w, 200, trail)
}

func (s *Server) handleAlerts(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v > 0 && v <= 200 {
		limit = v
	}
	writeJSON(w, 200, s.engine.RecentAlerts(limit))
}

// Stats is the live system and fleet summary.
type Stats struct {
	Ingest    Snapshot      `json:"ingest"`
	Fleet     fleet.Summary `json:"fleet"`
	WSClients int           `json:"ws_clients"`
	Store     string        `json:"store"`
	Database  bool          `json:"database"`
}

func (s *Server) stats() Stats {
	return Stats{
		Ingest: s.metrics.Snapshot(), Fleet: s.engine.Summary(),
		WSClients: s.hub.Clients(), Store: s.live.Name(), Database: s.db != nil,
	}
}

func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, s.stats()) }

func (s *Server) handleReport(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeErr(w, http.StatusServiceUnavailable, "no database configured")
		return
	}
	rep, err := s.db.Report24h(r.Context(), s.opt.DelayAfter.Minutes())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, 200, rep)
}

// ---------- WebSocket ----------

type wsMessage struct {
	Type     string             `json:"type"` // "snapshot" or "update"
	Vehicles []fleet.Vehicle    `json:"vehicles"`
	Alerts   []fleet.AlertEvent `json:"alerts,omitempty"`
	Recent   []fleet.Alert      `json:"recent,omitempty"`
	Stats    Stats              `json:"stats"`
	SentAt   time.Time          `json:"sent_at"`
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	first, _ := json.Marshal(wsMessage{
		Type: "snapshot", Vehicles: s.engine.Vehicles(), Recent: s.engine.RecentAlerts(50),
		Stats: s.stats(), SentAt: time.Now(),
	})
	s.hub.Serve(w, r, first)
}

// broadcastLoop sends only what changed since the last tick, so the message size
// grows with fleet activity rather than with fleet size.
func (s *Server) broadcastLoop(ctx context.Context) {
	t := time.NewTicker(s.opt.BroadcastEvery)
	defer t.Stop()
	var ver uint64
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			changed, v := s.engine.Changed(ver)
			ver = v
			s.alertMu.Lock()
			alerts := s.pending
			s.pending = nil
			s.alertMu.Unlock()
			if s.hub.Clients() == 0 {
				continue
			}
			if changed == nil {
				changed = []fleet.Vehicle{}
			}
			msg, err := json.Marshal(wsMessage{Type: "update", Vehicles: changed, Alerts: alerts, Stats: s.stats(), SentAt: time.Now()})
			if err == nil {
				s.hub.Broadcast(msg)
			}
		}
	}
}

// ---------- persistence ----------

func (s *Server) liveStoreLoop(ctx context.Context) {
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	var ver uint64
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			changed, v := s.engine.Changed(ver)
			if len(changed) == 0 {
				ver = v
				continue
			}
			c, cancel := context.WithTimeout(ctx, 3*time.Second)
			err := s.live.Save(c, changed)
			cancel()
			if err != nil {
				log.Printf("live store: %v", err)
				continue // retry the same changes next tick
			}
			ver = v
		}
	}
}

// positionsLoop writes a sample of every moving vehicle's position every PersistEvery.
// Sampling keeps history small enough for a free-tier database.
func (s *Server) positionsLoop(ctx context.Context) {
	t := time.NewTicker(s.opt.PersistEvery)
	defer t.Stop()
	var ver uint64
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			changed, v := s.engine.Changed(ver)
			c, cancel := context.WithTimeout(ctx, 10*time.Second)
			if err := s.db.SavePositions(c, changed); err != nil {
				log.Printf("save positions: %v", err)
				cancel()
				continue
			}
			for _, veh := range changed {
				if veh.Status == fleet.StatusCompleted && veh.TripID != "" {
					if _, done := s.finished.LoadOrStore(veh.TripID, true); !done {
						if err := s.db.FinishTrip(c, veh.TripID, veh.LastSeen, veh.DelayMin); err != nil {
							log.Printf("finish trip: %v", err)
						}
					}
				}
			}
			cancel()
			ver = v
		}
	}
}

func (s *Server) alertsLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case a := <-s.alertsDB:
			c, cancel := context.WithTimeout(ctx, 5*time.Second)
			if err := s.db.SaveAlert(c, a); err != nil {
				log.Printf("save alert: %v", err)
			}
			cancel()
		}
	}
}

func (s *Server) sweepLoop(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.engine.Sweep()
		}
	}
}

func (s *Server) pruneLoop(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c, cancel := context.WithTimeout(ctx, time.Minute)
			if err := s.db.Prune(c, s.opt.Retention); err != nil {
				log.Printf("prune: %v", err)
			}
			cancel()
		}
	}
}

// ---------- helpers ----------

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}
