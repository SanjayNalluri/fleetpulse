package sim

import (
	"fmt"
	"math"
	"math/rand"

	"github.com/SanjayNalluri/fleetpulse/internal/geo"
)

// PlanStops picks n delivery stops within radiusKm of the depot and orders them
// with a nearest-neighbour tour, so the van does not zig-zag across the city.
func PlanStops(rng *rand.Rand, d Depot, n int, radiusKm float64) []NamedStop {
	pts := make([]geo.Point, n)
	for i := range pts {
		r := radiusKm * (0.35 + 0.65*math.Sqrt(rng.Float64())) * 1000
		th := rng.Float64() * 2 * math.Pi
		pts[i] = offset(d.Point, r*math.Cos(th), r*math.Sin(th))
	}
	// nearest-neighbour ordering from the depot
	ordered := make([]geo.Point, 0, n)
	used := make([]bool, n)
	cur := d.Point
	for len(ordered) < n {
		best, bestD := -1, math.Inf(1)
		for i, p := range pts {
			if used[i] {
				continue
			}
			if dd := geo.Haversine(cur, p); dd < bestD {
				best, bestD = i, dd
			}
		}
		used[best] = true
		ordered = append(ordered, pts[best])
		cur = pts[best]
	}
	out := make([]NamedStop, n)
	for i, p := range ordered {
		out[i] = NamedStop{Name: fmt.Sprintf("Drop %d", i+1), Point: p}
	}
	return out
}

// offset moves p by dx metres east and dy metres north.
func offset(p geo.Point, dx, dy float64) geo.Point {
	const m = 111320.0
	return geo.Point{Lat: p.Lat + dy/m, Lng: p.Lng + dx/(m*math.Cos(p.Lat*math.Pi/180))}
}

// SyntheticPath joins waypoints with grid-like legs (east-west, then north-south),
// a rough stand-in for city roads used when the road router is unreachable.
func SyntheticPath(waypoints []geo.Point) []geo.Point {
	var out []geo.Point
	for i := 0; i+1 < len(waypoints); i++ {
		a, b := waypoints[i], waypoints[i+1]
		corner := geo.Point{Lat: a.Lat, Lng: b.Lng}
		out = appendLeg(out, a, corner)
		out = appendLeg(out, corner, b)
	}
	return Simplify(out, 15)
}

func appendLeg(out []geo.Point, a, b geo.Point) []geo.Point {
	d := geo.Haversine(a, b)
	steps := int(math.Max(1, d/50))
	for s := 0; s <= steps; s++ {
		if len(out) > 0 && s == 0 {
			continue
		}
		out = append(out, geo.Interpolate(a, b, float64(s)/float64(steps)))
	}
	return out
}

// Simplify drops points closer than minM metres to the previous kept point.
func Simplify(pts []geo.Point, minM float64) []geo.Point {
	if len(pts) < 3 {
		return pts
	}
	out := []geo.Point{pts[0]}
	for _, p := range pts[1 : len(pts)-1] {
		if geo.Haversine(out[len(out)-1], p) >= minM {
			out = append(out, p)
		}
	}
	return append(out, pts[len(pts)-1])
}

// PathLength returns the length of a path in metres.
func PathLength(pts []geo.Point) float64 {
	return geo.NewPolyline(pts).Length()
}
