package geo

import (
	"math"
	"testing"
)

func TestHaversineKnownDistance(t *testing.T) {
	// India Gate to Connaught Place is about 2.4 km in a straight line
	indiaGate := Point{28.6129, 77.2295}
	cp := Point{28.6315, 77.2167}
	d := Haversine(indiaGate, cp)
	if d < 2300 || d > 2500 {
		t.Fatalf("got %.0f m, want ~2400 m", d)
	}
}

func TestPolylineLengthAndPointAt(t *testing.T) {
	a := Point{28.60, 77.20}
	b := Point{28.61, 77.20} // ~1.11 km north
	c := Point{28.61, 77.21} // ~0.98 km east
	pl := NewPolyline([]Point{a, b, c})
	want := Haversine(a, b) + Haversine(b, c)
	if math.Abs(pl.Length()-want) > 1e-6 {
		t.Fatalf("length %.1f, want %.1f", pl.Length(), want)
	}
	mid, seg := pl.PointAt(Haversine(a, b) / 2)
	if seg != 0 || math.Abs(mid.Lat-28.605) > 1e-4 {
		t.Fatalf("midpoint %+v seg %d", mid, seg)
	}
	end, _ := pl.PointAt(1e9)
	if end != c {
		t.Fatalf("PointAt beyond end = %+v, want last point", end)
	}
}

func TestProjectOnRouteAndOffRoute(t *testing.T) {
	pl := NewPolyline([]Point{{28.60, 77.20}, {28.61, 77.20}, {28.61, 77.21}})
	// a point 50 m east of the first leg, halfway up
	on := Point{28.605, 77.20 + 50/(111320*math.Cos(28.605*math.Pi/180))}
	m := pl.Project(on, -1, 0)
	if m.Segment != 0 || math.Abs(m.CrossTrack-50) > 2 {
		t.Fatalf("on-route match %+v", m)
	}
	if math.Abs(m.Progress-pl.Cum[1]/2) > 5 {
		t.Fatalf("progress %.1f, want ~%.1f", m.Progress, pl.Cum[1]/2)
	}
	far := Point{28.59, 77.25}
	if m := pl.Project(far, -1, 0); m.CrossTrack < 3000 {
		t.Fatalf("far point should be >3 km away, got %.0f", m.CrossTrack)
	}
}

func TestProjectWindowUsesHint(t *testing.T) {
	pts := make([]Point, 200)
	for i := range pts {
		pts[i] = Point{28.60 + float64(i)*0.0005, 77.20}
	}
	pl := NewPolyline(pts)
	q := pts[150]
	m := pl.Project(q, 148, 10)
	if m.Segment < 148 || m.CrossTrack > 1 {
		t.Fatalf("windowed match %+v", m)
	}
}
