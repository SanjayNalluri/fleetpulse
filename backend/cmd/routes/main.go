// Command routes builds internal/sim/delhi_routes.json: one delivery round per van,
// routed on real Delhi roads with the public OSRM server (OpenStreetMap data).
//
//	go run ./cmd/routes              # real roads (needs internet)
//	go run ./cmd/routes -synthetic   # offline fallback with grid-like paths
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math/rand"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/SanjayNalluri/fleetpulse/internal/geo"
	"github.com/SanjayNalluri/fleetpulse/internal/sim"
)

func main() {
	out := flag.String("out", "internal/sim/delhi_routes.json", "output file")
	vans := flag.Int("vans", 50, "number of vans (spread across the 5 depots)")
	stops := flag.Int("stops", 6, "delivery stops per round")
	radius := flag.Float64("radius", 5, "max distance of stops from the depot (km)")
	osrm := flag.String("osrm", "https://router.project-osrm.org", "OSRM server")
	synthetic := flag.Bool("synthetic", false, "do not call OSRM; use grid-like paths")
	seed := flag.Int64("seed", 7, "random seed")
	flag.Parse()

	rng := rand.New(rand.NewSource(*seed))
	client := &http.Client{Timeout: 30 * time.Second}
	var routes []sim.Route
	osrmOK := 0
	for i := 0; i < *vans; i++ {
		d := sim.Depots[i%len(sim.Depots)]
		id := fmt.Sprintf("DL-%s-%02d", code(d.Name), i/len(sim.Depots)+1)
		st := sim.PlanStops(rng, d, *stops, *radius)
		way := []geo.Point{d.Point}
		for _, s := range st {
			way = append(way, s.Point)
		}
		way = append(way, d.Point)

		r := sim.Route{VehicleID: id, Depot: d.Name, DepotAt: d.Point, Stops: st}
		if !*synthetic {
			path, dist, dur, err := route(client, *osrm, way)
			if err == nil {
				r.Path, r.DistanceM, r.DurationS, r.Source = sim.Simplify(path, 15), dist, dur, "osrm"
				osrmOK++
			} else {
				log.Printf("%s: OSRM failed (%v), using synthetic path", id, err)
			}
			time.Sleep(1100 * time.Millisecond) // the public demo server allows ~1 request/second
		}
		if r.Path == nil {
			r.Path = sim.SyntheticPath(way)
			r.DistanceM = sim.PathLength(r.Path)
			r.DurationS = r.DistanceM / 8.3 // ~30 km/h free flow
			r.Source = "synthetic"
		}
		// snap stops onto the path so they sit on the road
		pl := geo.NewPolyline(r.Path)
		for j := range r.Stops {
			m := pl.Project(r.Stops[j].Point, -1, 0)
			r.Stops[j].Point, _ = pl.PointAt(m.Progress)
		}
		routes = append(routes, r)
		log.Printf("%-14s %-15s %5.1f km  %s", id, d.Name, r.DistanceM/1000, r.Source)
	}
	b, err := json.Marshal(routes)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(*out, b, 0o644); err != nil {
		log.Fatal(err)
	}
	log.Printf("wrote %d routes (%d on real roads) to %s (%.0f KB)", len(routes), osrmOK, *out, float64(len(b))/1024)
}

func code(name string) string {
	parts := strings.Fields(name)
	return strings.ToUpper(parts[0][:3])
}

type osrmResp struct {
	Code   string `json:"code"`
	Routes []struct {
		Distance float64 `json:"distance"`
		Duration float64 `json:"duration"`
		Geometry struct {
			Coordinates [][2]float64 `json:"coordinates"` // [lng, lat]
		} `json:"geometry"`
	} `json:"routes"`
}

func route(c *http.Client, base string, way []geo.Point) ([]geo.Point, float64, float64, error) {
	coords := make([]string, len(way))
	for i, p := range way {
		coords[i] = fmt.Sprintf("%.6f,%.6f", p.Lng, p.Lat)
	}
	url := fmt.Sprintf("%s/route/v1/driving/%s?overview=full&geometries=geojson", base, strings.Join(coords, ";"))
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("User-Agent", "FleetPulse route builder (student project)")
	resp, err := c.Do(req)
	if err != nil {
		return nil, 0, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, 0, 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var or osrmResp
	if err := json.NewDecoder(resp.Body).Decode(&or); err != nil {
		return nil, 0, 0, err
	}
	if or.Code != "Ok" || len(or.Routes) == 0 {
		return nil, 0, 0, fmt.Errorf("OSRM code %s", or.Code)
	}
	rt := or.Routes[0]
	pts := make([]geo.Point, len(rt.Geometry.Coordinates))
	for i, c := range rt.Geometry.Coordinates {
		pts[i] = geo.Point{Lat: c[1], Lng: c[0]}
	}
	return pts, rt.Distance, rt.Duration, nil
}
