// Package geo has the distance and route-matching maths used by FleetPulse.
package geo

import "math"

const earthRadiusM = 6371000.0

// Point is a latitude/longitude pair in degrees.
type Point struct {
	Lat float64 `json:"lat"`
	Lng float64 `json:"lng"`
}

// Haversine returns the great-circle distance between two points in metres.
func Haversine(a, b Point) float64 {
	lat1, lat2 := rad(a.Lat), rad(b.Lat)
	dLat := lat2 - lat1
	dLng := rad(b.Lng - a.Lng)
	h := math.Sin(dLat/2)*math.Sin(dLat/2) + math.Cos(lat1)*math.Cos(lat2)*math.Sin(dLng/2)*math.Sin(dLng/2)
	return 2 * earthRadiusM * math.Asin(math.Min(1, math.Sqrt(h)))
}

func rad(d float64) float64 { return d * math.Pi / 180 }

// Interpolate returns the point a fraction t (0..1) of the way from a to b.
func Interpolate(a, b Point, t float64) Point {
	return Point{Lat: a.Lat + (b.Lat-a.Lat)*t, Lng: a.Lng + (b.Lng-a.Lng)*t}
}

// Bearing returns the initial compass bearing from a to b in degrees (0 = north).
func Bearing(a, b Point) float64 {
	lat1, lat2 := rad(a.Lat), rad(b.Lat)
	dLng := rad(b.Lng - a.Lng)
	y := math.Sin(dLng) * math.Cos(lat2)
	x := math.Cos(lat1)*math.Sin(lat2) - math.Sin(lat1)*math.Cos(lat2)*math.Cos(dLng)
	return math.Mod(math.Atan2(y, x)*180/math.Pi+360, 360)
}

// Polyline is a route with pre-computed cumulative distances, so a GPS ping
// can be matched to "how far along the route" the vehicle is.
type Polyline struct {
	Points []Point
	Cum    []float64 // Cum[i] = distance in metres from Points[0] to Points[i]
}

// NewPolyline builds a Polyline from points.
func NewPolyline(pts []Point) *Polyline {
	cum := make([]float64, len(pts))
	for i := 1; i < len(pts); i++ {
		cum[i] = cum[i-1] + Haversine(pts[i-1], pts[i])
	}
	return &Polyline{Points: pts, Cum: cum}
}

// Length is the total route length in metres.
func (p *Polyline) Length() float64 {
	if len(p.Cum) == 0 {
		return 0
	}
	return p.Cum[len(p.Cum)-1]
}

// PointAt returns the point a given distance (metres) along the route,
// and the index of the segment it lies on.
func (p *Polyline) PointAt(d float64) (Point, int) {
	n := len(p.Points)
	if n == 0 {
		return Point{}, 0
	}
	if d <= 0 {
		return p.Points[0], 0
	}
	if d >= p.Length() {
		return p.Points[n-1], n - 2
	}
	// binary search for the segment containing d
	lo, hi := 0, n-1
	for lo < hi-1 {
		mid := (lo + hi) / 2
		if p.Cum[mid] <= d {
			lo = mid
		} else {
			hi = mid
		}
	}
	seg := p.Cum[hi] - p.Cum[lo]
	if seg == 0 {
		return p.Points[lo], lo
	}
	return Interpolate(p.Points[lo], p.Points[hi], (d-p.Cum[lo])/seg), lo
}

// Match is the result of projecting a GPS point onto a route.
type Match struct {
	Progress   float64 // metres along the route
	CrossTrack float64 // metres between the GPS point and the route
	Segment    int     // index of the matched segment
}

// Project finds the closest point on the route to q. To stay fast and to stop a
// ping from snapping to a far part of a route that loops back on itself, it
// searches a window of segments around the previous match (hint). Pass hint < 0
// to search the whole route.
func (p *Polyline) Project(q Point, hint, window int) Match {
	n := len(p.Points)
	if n < 2 {
		if n == 1 {
			return Match{CrossTrack: Haversine(q, p.Points[0])}
		}
		return Match{CrossTrack: math.Inf(1)}
	}
	from, to := 0, n-2
	if hint >= 0 {
		from = max(0, hint-window/4)
		to = min(n-2, hint+window)
	}
	// Local equirectangular projection around q: accurate to well under a metre
	// at city scale, and far cheaper than spherical geometry per segment.
	kx := earthRadiusM * math.Cos(rad(q.Lat)) * math.Pi / 180
	ky := earthRadiusM * math.Pi / 180
	best := Match{CrossTrack: math.Inf(1)}
	for i := from; i <= to; i++ {
		a, b := p.Points[i], p.Points[i+1]
		ax, ay := (a.Lng-q.Lng)*kx, (a.Lat-q.Lat)*ky
		bx, by := (b.Lng-q.Lng)*kx, (b.Lat-q.Lat)*ky
		dx, dy := bx-ax, by-ay
		l2 := dx*dx + dy*dy
		t := 0.0
		if l2 > 0 {
			t = math.Max(0, math.Min(1, -(ax*dx+ay*dy)/l2))
		}
		px, py := ax+t*dx, ay+t*dy
		d := math.Hypot(px, py)
		if d < best.CrossTrack {
			best = Match{
				Progress:   p.Cum[i] + t*(p.Cum[i+1]-p.Cum[i]),
				CrossTrack: d,
				Segment:    i,
			}
		}
	}
	return best
}
