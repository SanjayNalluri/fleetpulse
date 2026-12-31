// Package store keeps the latest position of every vehicle in a fast key-value
// store (Redis in production, memory for local runs and tests) and answers
// "which vans are nearest to this point?" queries.
package store

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"sync"

	"github.com/redis/go-redis/v9"

	"github.com/SanjayNalluri/fleetpulse/internal/fleet"
	"github.com/SanjayNalluri/fleetpulse/internal/geo"
)

// Nearby is one result of a radius search.
type Nearby struct {
	VehicleID string  `json:"vehicle_id"`
	DistKm    float64 `json:"dist_km"`
}

// LiveStore stores latest vehicle positions.
type LiveStore interface {
	Save(ctx context.Context, vs []fleet.Vehicle) error
	Near(ctx context.Context, lat, lng, km float64, limit int) ([]Nearby, error)
	Get(ctx context.Context, id string) (fleet.Vehicle, bool, error)
	Name() string
	Close() error
}

// ---------- memory ----------

// Memory is an in-process LiveStore.
type Memory struct {
	mu sync.RWMutex
	m  map[string]fleet.Vehicle
}

// NewMemory creates an empty Memory store.
func NewMemory() *Memory { return &Memory{m: map[string]fleet.Vehicle{}} }

func (s *Memory) Name() string { return "memory" }
func (s *Memory) Close() error { return nil }

func (s *Memory) Save(_ context.Context, vs []fleet.Vehicle) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, v := range vs {
		s.m[v.VehicleID] = v
	}
	return nil
}

func (s *Memory) Get(_ context.Context, id string) (fleet.Vehicle, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.m[id]
	return v, ok, nil
}

func (s *Memory) Near(_ context.Context, lat, lng, km float64, limit int) ([]Nearby, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	q := geo.Point{Lat: lat, Lng: lng}
	var out []Nearby
	for id, v := range s.m {
		d := geo.Haversine(q, geo.Point{Lat: v.Lat, Lng: v.Lng}) / 1000
		if d <= km {
			out = append(out, Nearby{VehicleID: id, DistKm: d})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].DistKm < out[j].DistKm })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ---------- redis ----------

const (
	geoKey     = "fleetpulse:geo"
	vehicleKey = "fleetpulse:vehicle:"
)

// Redis is a LiveStore backed by Redis hashes and a GEO set.
type Redis struct{ c *redis.Client }

// NewRedis connects using a redis:// or rediss:// URL.
func NewRedis(ctx context.Context, url string) (*Redis, error) {
	opt, err := redis.ParseURL(url)
	if err != nil {
		return nil, fmt.Errorf("parse REDIS_URL: %w", err)
	}
	c := redis.NewClient(opt)
	if err := c.Ping(ctx).Err(); err != nil {
		return nil, fmt.Errorf("redis ping: %w", err)
	}
	return &Redis{c: c}, nil
}

func (s *Redis) Name() string { return "redis" }
func (s *Redis) Close() error { return s.c.Close() }

// Save writes all vehicles in one pipelined round trip.
func (s *Redis) Save(ctx context.Context, vs []fleet.Vehicle) error {
	if len(vs) == 0 {
		return nil
	}
	pipe := s.c.Pipeline()
	locs := make([]*redis.GeoLocation, 0, len(vs))
	for _, v := range vs {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		pipe.Set(ctx, vehicleKey+v.VehicleID, b, 0)
		locs = append(locs, &redis.GeoLocation{Name: v.VehicleID, Longitude: v.Lng, Latitude: v.Lat})
	}
	pipe.GeoAdd(ctx, geoKey, locs...)
	_, err := pipe.Exec(ctx)
	return err
}

func (s *Redis) Get(ctx context.Context, id string) (fleet.Vehicle, bool, error) {
	var v fleet.Vehicle
	b, err := s.c.Get(ctx, vehicleKey+id).Bytes()
	if err == redis.Nil {
		return v, false, nil
	}
	if err != nil {
		return v, false, err
	}
	return v, true, json.Unmarshal(b, &v)
}

// Near uses GEOSEARCH, so the radius query runs inside Redis.
func (s *Redis) Near(ctx context.Context, lat, lng, km float64, limit int) ([]Nearby, error) {
	res, err := s.c.GeoSearchLocation(ctx, geoKey, &redis.GeoSearchLocationQuery{
		GeoSearchQuery: redis.GeoSearchQuery{
			Longitude: lng, Latitude: lat, Radius: km, RadiusUnit: "km", Sort: "ASC", Count: limit,
		},
		WithDist: true,
	}).Result()
	if err != nil {
		return nil, err
	}
	out := make([]Nearby, 0, len(res))
	for _, r := range res {
		out = append(out, Nearby{VehicleID: r.Name, DistKm: r.Dist})
	}
	return out, nil
}
