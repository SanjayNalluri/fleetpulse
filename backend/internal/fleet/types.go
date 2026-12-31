// Package fleet holds the live state of every vehicle and the alert rules.
package fleet

import (
	"time"

	"github.com/SanjayNalluri/fleetpulse/internal/geo"
)

// Status of a vehicle, shown as a colour on the map.
type Status string

const (
	StatusOnTime    Status = "on_time"
	StatusDelayed   Status = "delayed"
	StatusIdle      Status = "idle"
	StatusOffRoute  Status = "off_route"
	StatusCompleted Status = "completed"
	StatusNoTrip    Status = "no_trip"
	StatusOffline   Status = "offline"
)

// Ping is one GPS reading sent by a vehicle.
type Ping struct {
	VehicleID string    `json:"vehicle_id"`
	Lat       float64   `json:"lat"`
	Lng       float64   `json:"lng"`
	SpeedKmh  float64   `json:"speed_kmh"`
	Heading   float64   `json:"heading"`
	Timestamp time.Time `json:"ts"`
}

// Stop is a delivery drop on a trip.
type Stop struct {
	Name     string    `json:"name"`
	Point    geo.Point `json:"point"`
	Progress float64   `json:"progress_m"` // metres along the route
}

// Trip is the planned route a vehicle has to drive.
type Trip struct {
	TripID     string      `json:"trip_id"`
	VehicleID  string      `json:"vehicle_id"`
	Depot      string      `json:"depot"`
	Route      []geo.Point `json:"route"`
	Stops      []Stop      `json:"stops"`
	StartedAt  time.Time   `json:"started_at"`
	PlannedEnd time.Time   `json:"planned_end"`
	DistanceM  float64     `json:"distance_m"`
	DwellSec   float64     `json:"dwell_sec"` // planned time at each stop
	polyline   *geo.Polyline
}

// Polyline returns the trip's route geometry (built once).
func (t *Trip) Polyline() *geo.Polyline {
	if t.polyline == nil {
		t.polyline = geo.NewPolyline(t.Route)
	}
	return t.polyline
}

// Vehicle is the live state of one van.
type Vehicle struct {
	VehicleID   string    `json:"vehicle_id"`
	TripID      string    `json:"trip_id,omitempty"`
	Depot       string    `json:"depot,omitempty"`
	Lat         float64   `json:"lat"`
	Lng         float64   `json:"lng"`
	SpeedKmh    float64   `json:"speed_kmh"`
	Heading     float64   `json:"heading"`
	Status      Status    `json:"status"`
	ProgressPct float64   `json:"progress_pct"`
	RemainingKm float64   `json:"remaining_km"`
	ETA         time.Time `json:"eta"`
	PlannedEnd  time.Time `json:"planned_end"`
	DelayMin    float64   `json:"delay_min"`
	OffRouteM   float64   `json:"off_route_m"`
	IdleSec     float64   `json:"idle_sec"`
	StopsDone   int       `json:"stops_done"`
	StopsTotal  int       `json:"stops_total"`
	LastSeen    time.Time `json:"last_seen"`
	Version     uint64    `json:"-"`
}

// AlertType is the kind of problem detected.
type AlertType string

const (
	AlertDelayed  AlertType = "delayed"
	AlertIdle     AlertType = "idle"
	AlertOffRoute AlertType = "off_route"
	AlertOffline  AlertType = "offline"
)

// Alert is raised when a vehicle enters a problem state and closed when it leaves it.
type Alert struct {
	ID         int64      `json:"id"`
	VehicleID  string     `json:"vehicle_id"`
	TripID     string     `json:"trip_id,omitempty"`
	Type       AlertType  `json:"type"`
	Message    string     `json:"message"`
	Lat        float64    `json:"lat"`
	Lng        float64    `json:"lng"`
	RaisedAt   time.Time  `json:"raised_at"`
	ResolvedAt *time.Time `json:"resolved_at,omitempty"`
}
