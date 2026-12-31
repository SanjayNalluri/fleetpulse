package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/SanjayNalluri/fleetpulse/internal/fleet"
	"github.com/SanjayNalluri/fleetpulse/internal/geo"
	"github.com/SanjayNalluri/fleetpulse/internal/store"
)

func newTestServer(t *testing.T, key string) (*httptest.Server, *Server) {
	t.Helper()
	s := New(Options{IngestKey: key, BroadcastEvery: 50 * time.Millisecond}, fleet.DefaultConfig(), store.NewMemory(), nil)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s.Run(ctx)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return ts, s
}

func post(t *testing.T, url, key string, body any) *http.Response {
	t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, url, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("X-API-Key", key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func route() []geo.Point {
	pts := make([]geo.Point, 50)
	for i := range pts {
		pts[i] = geo.Point{Lat: 28.60 + float64(i)*0.0005, Lng: 77.20}
	}
	return pts
}

func TestIngestFlow(t *testing.T) {
	ts, _ := newTestServer(t, "secret")

	if r := post(t, ts.URL+"/api/pings", "", fleet.Ping{VehicleID: "V1", Lat: 28.6, Lng: 77.2}); r.StatusCode != 401 {
		t.Fatalf("no key: got %d, want 401", r.StatusCode)
	}
	trip := map[string]any{"vehicle_id": "V1", "depot": "Okhla", "route": route(), "planned_duration_sec": 600}
	if r := post(t, ts.URL+"/api/trips", "secret", trip); r.StatusCode != 201 {
		t.Fatalf("start trip: %d", r.StatusCode)
	}
	pings := []fleet.Ping{
		{VehicleID: "V1", Lat: 28.6010, Lng: 77.2, SpeedKmh: 25},
		{VehicleID: "V2", Lat: 28.7000, Lng: 77.1, SpeedKmh: 10},
	}
	if r := post(t, ts.URL+"/api/pings", "secret", pings); r.StatusCode != 202 {
		t.Fatalf("batch pings: %d", r.StatusCode)
	}
	if r := post(t, ts.URL+"/api/pings", "secret", fleet.Ping{VehicleID: "V1", Lat: 120, Lng: 77}); r.StatusCode != 400 {
		t.Fatalf("bad lat: got %d, want 400", r.StatusCode)
	}

	resp, _ := http.Get(ts.URL + "/api/vehicles")
	var vs []fleet.Vehicle
	json.NewDecoder(resp.Body).Decode(&vs)
	resp.Body.Close()
	if len(vs) != 2 || vs[0].VehicleID != "V1" || vs[0].Status != fleet.StatusOnTime || vs[1].Status != fleet.StatusNoTrip {
		t.Fatalf("vehicles = %+v", vs)
	}

	time.Sleep(700 * time.Millisecond) // let the live store flush
	resp, _ = http.Get(ts.URL + "/api/vehicles/near?lat=28.6&lng=77.2&km=3")
	var near struct {
		Results []struct {
			VehicleID string  `json:"vehicle_id"`
			DistKm    float64 `json:"dist_km"`
		} `json:"results"`
	}
	json.NewDecoder(resp.Body).Decode(&near)
	resp.Body.Close()
	if len(near.Results) != 1 || near.Results[0].VehicleID != "V1" {
		t.Fatalf("near = %+v", near)
	}

	resp, _ = http.Get(ts.URL + "/api/stats")
	var st Stats
	json.NewDecoder(resp.Body).Decode(&st)
	resp.Body.Close()
	if st.Ingest.PingsTotal != 2 || st.Ingest.PingsRejected != 1 || st.Fleet.Vehicles != 2 {
		t.Fatalf("stats = %+v", st)
	}
}

func TestWebSocketSnapshotThenUpdate(t *testing.T) {
	ts, _ := newTestServer(t, "")
	post(t, ts.URL+"/api/pings", "", fleet.Ping{VehicleID: "V1", Lat: 28.6, Lng: 77.2, SpeedKmh: 20})

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))

	var first wsMessage
	if err := conn.ReadJSON(&first); err != nil {
		t.Fatal(err)
	}
	if first.Type != "snapshot" || len(first.Vehicles) != 1 {
		t.Fatalf("first message = %s with %d vehicles", first.Type, len(first.Vehicles))
	}

	post(t, ts.URL+"/api/pings", "", fleet.Ping{VehicleID: "V9", Lat: 28.61, Lng: 77.21, SpeedKmh: 30})
	for {
		var m wsMessage
		if err := conn.ReadJSON(&m); err != nil {
			t.Fatal(err)
		}
		for _, v := range m.Vehicles {
			if m.Type == "update" && v.VehicleID == "V9" {
				return // the new vehicle arrived as a live update
			}
		}
	}
}
