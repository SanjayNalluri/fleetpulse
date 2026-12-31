// Package db stores trips, position history and alerts in PostgreSQL.
package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/lib/pq"

	"github.com/SanjayNalluri/fleetpulse/internal/fleet"
)

const schema = `
CREATE TABLE IF NOT EXISTS trips (
    trip_id     TEXT PRIMARY KEY,
    vehicle_id  TEXT        NOT NULL,
    depot       TEXT        NOT NULL,
    started_at  TIMESTAMPTZ NOT NULL,
    planned_end TIMESTAMPTZ NOT NULL,
    distance_m  DOUBLE PRECISION NOT NULL,
    stops       INT         NOT NULL,
    route       JSONB       NOT NULL,
    finished_at TIMESTAMPTZ,
    delay_min   DOUBLE PRECISION
);
CREATE INDEX IF NOT EXISTS trips_vehicle_idx ON trips (vehicle_id, started_at DESC);

CREATE TABLE IF NOT EXISTS positions (
    vehicle_id TEXT        NOT NULL,
    ts         TIMESTAMPTZ NOT NULL,
    lat        DOUBLE PRECISION NOT NULL,
    lng        DOUBLE PRECISION NOT NULL,
    speed_kmh  REAL        NOT NULL,
    status     TEXT        NOT NULL
);
CREATE INDEX IF NOT EXISTS positions_vehicle_ts_idx ON positions (vehicle_id, ts DESC);

CREATE TABLE IF NOT EXISTS alerts (
    id          BIGINT PRIMARY KEY,
    vehicle_id  TEXT        NOT NULL,
    trip_id     TEXT,
    type        TEXT        NOT NULL,
    message     TEXT        NOT NULL,
    lat         DOUBLE PRECISION NOT NULL,
    lng         DOUBLE PRECISION NOT NULL,
    raised_at   TIMESTAMPTZ NOT NULL,
    resolved_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS alerts_raised_idx ON alerts (raised_at DESC);
`

// DB wraps a PostgreSQL connection pool.
type DB struct{ sql *sql.DB }

// Open connects and creates the tables if they do not exist.
func Open(ctx context.Context, url string) (*DB, error) {
	conn, err := sql.Open("postgres", url)
	if err != nil {
		return nil, err
	}
	conn.SetMaxOpenConns(5)
	conn.SetConnMaxIdleTime(2 * time.Minute)
	if err := conn.PingContext(ctx); err != nil {
		return nil, fmt.Errorf("postgres ping: %w", err)
	}
	if _, err := conn.ExecContext(ctx, schema); err != nil {
		return nil, fmt.Errorf("create schema: %w", err)
	}
	return &DB{sql: conn}, nil
}

// Close closes the pool.
func (d *DB) Close() error { return d.sql.Close() }

// SaveTrip inserts a planned trip.
func (d *DB) SaveTrip(ctx context.Context, t *fleet.Trip) error {
	route, err := json.Marshal(t.Route)
	if err != nil {
		return err
	}
	_, err = d.sql.ExecContext(ctx, `
		INSERT INTO trips (trip_id, vehicle_id, depot, started_at, planned_end, distance_m, stops, route)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
		ON CONFLICT (trip_id) DO NOTHING`,
		t.TripID, t.VehicleID, t.Depot, t.StartedAt, t.PlannedEnd, t.DistanceM, len(t.Stops), route)
	return err
}

// FinishTrip records when a trip ended and how late it was.
func (d *DB) FinishTrip(ctx context.Context, tripID string, at time.Time, delayMin float64) error {
	_, err := d.sql.ExecContext(ctx,
		`UPDATE trips SET finished_at=$2, delay_min=$3 WHERE trip_id=$1 AND finished_at IS NULL`,
		tripID, at, delayMin)
	return err
}

// SavePositions bulk-loads position rows with COPY, the fastest insert path in Postgres.
func (d *DB) SavePositions(ctx context.Context, vs []fleet.Vehicle) error {
	if len(vs) == 0 {
		return nil
	}
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, pq.CopyIn("positions", "vehicle_id", "ts", "lat", "lng", "speed_kmh", "status"))
	if err != nil {
		tx.Rollback()
		return err
	}
	for _, v := range vs {
		if _, err := stmt.ExecContext(ctx, v.VehicleID, v.LastSeen, v.Lat, v.Lng, v.SpeedKmh, string(v.Status)); err != nil {
			stmt.Close()
			tx.Rollback()
			return err
		}
	}
	if _, err := stmt.ExecContext(ctx); err != nil {
		stmt.Close()
		tx.Rollback()
		return err
	}
	if err := stmt.Close(); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

// SaveAlert inserts a new alert or records its resolution.
func (d *DB) SaveAlert(ctx context.Context, a fleet.Alert) error {
	_, err := d.sql.ExecContext(ctx, `
		INSERT INTO alerts (id, vehicle_id, trip_id, type, message, lat, lng, raised_at, resolved_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
		ON CONFLICT (id) DO UPDATE SET resolved_at = EXCLUDED.resolved_at, message = EXCLUDED.message`,
		a.ID, a.VehicleID, a.TripID, string(a.Type), a.Message, a.Lat, a.Lng, a.RaisedAt, a.ResolvedAt)
	return err
}

// Trail is one point of a vehicle's recent path.
type Trail struct {
	TS       time.Time `json:"ts"`
	Lat      float64   `json:"lat"`
	Lng      float64   `json:"lng"`
	SpeedKmh float64   `json:"speed_kmh"`
	Status   string    `json:"status"`
}

// History returns a vehicle's positions for the last N minutes, oldest first.
func (d *DB) History(ctx context.Context, vehicleID string, minutes int) ([]Trail, error) {
	rows, err := d.sql.QueryContext(ctx, `
		SELECT ts, lat, lng, speed_kmh, status FROM positions
		WHERE vehicle_id=$1 AND ts > now() - make_interval(mins => $2)
		ORDER BY ts`, vehicleID, minutes)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Trail
	for rows.Next() {
		var t Trail
		if err := rows.Scan(&t.TS, &t.Lat, &t.Lng, &t.SpeedKmh, &t.Status); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// Report is a 24-hour summary for the dashboard.
type Report struct {
	TripsFinished   int                `json:"trips_finished"`
	OnTimePct       float64            `json:"on_time_pct"`
	AvgDelayMin     float64            `json:"avg_delay_min"`
	AlertsByType    map[string]int     `json:"alerts_by_type"`
	AvgResolveMin   map[string]float64 `json:"avg_resolve_min"`
	PositionsStored int64              `json:"positions_stored"`
}

// Report24h summarises the last 24 hours.
func (d *DB) Report24h(ctx context.Context, delayAfterMin float64) (Report, error) {
	r := Report{AlertsByType: map[string]int{}, AvgResolveMin: map[string]float64{}}
	err := d.sql.QueryRowContext(ctx, `
		SELECT count(*),
		       COALESCE(100.0 * avg(CASE WHEN delay_min <= $1 THEN 1 ELSE 0 END), 0),
		       COALESCE(avg(GREATEST(delay_min, 0)), 0)
		FROM trips WHERE finished_at > now() - interval '24 hours'`, delayAfterMin).
		Scan(&r.TripsFinished, &r.OnTimePct, &r.AvgDelayMin)
	if err != nil {
		return r, err
	}
	rows, err := d.sql.QueryContext(ctx, `
		SELECT type, count(*),
		       COALESCE(avg(EXTRACT(EPOCH FROM resolved_at - raised_at)) / 60, 0)
		FROM alerts WHERE raised_at > now() - interval '24 hours' GROUP BY type`)
	if err != nil {
		return r, err
	}
	defer rows.Close()
	for rows.Next() {
		var typ string
		var n int
		var avg float64
		if err := rows.Scan(&typ, &n, &avg); err != nil {
			return r, err
		}
		r.AlertsByType[typ] = n
		r.AvgResolveMin[typ] = avg
	}
	if err := rows.Err(); err != nil {
		return r, err
	}
	err = d.sql.QueryRowContext(ctx, `SELECT count(*) FROM positions`).Scan(&r.PositionsStored)
	return r, err
}

// Prune deletes positions and alerts older than the retention window, to stay inside free-tier storage.
func (d *DB) Prune(ctx context.Context, keep time.Duration) error {
	cut := time.Now().Add(-keep)
	if _, err := d.sql.ExecContext(ctx, `DELETE FROM positions WHERE ts < $1`, cut); err != nil {
		return err
	}
	if _, err := d.sql.ExecContext(ctx, `DELETE FROM alerts WHERE raised_at < $1`, cut); err != nil {
		return err
	}
	_, err := d.sql.ExecContext(ctx, `DELETE FROM trips WHERE started_at < $1`, cut)
	return err
}
