# FleetPulse — Real-Time Fleet Tracking for Last-Mile Delivery

**A delivery company in Delhi cannot see where its vans are right now, so it finds out a delivery is late only when the customer complains.**

FleetPulse takes a GPS ping from every van every 2 seconds and matches it to the van's planned route. It predicts each van's arrival time and flags problems as they happen: vans running late, vans stuck in one place, and vans that leave their route. Everything is shown on a live map that updates every second.

**Author:** Sanjay Nalluri, IIT Kharagpur

🔗 **Live dashboard:** https://fleetpulse-delta-liard.vercel.app · **API:** https://fleetpulse-production-5c851e0d.up.railway.app/api/stats

---

## What it does

| | |
|---|---|
| **Live map** | 50 vans from 5 Delhi depots (Okhla, Mundka, Patparganj, Kirti Nagar, Dwarka) move on real roads, coloured by status. Click a van to see its route, its stops, the path it has driven and its predicted ETA. |
| **Delay prediction** | Each ping is projected onto the planned route to measure how far the van has got. The ETA blends the planned pace with the pace the van has actually achieved, trusting the real pace more as the trip goes on. A van predicted to be more than 5 minutes late is flagged *before* it is late. |
| **Idle detection** | A van below 3 km/h for 3 minutes (a breakdown, a long wait) is flagged as idle. |
| **Route deviation** | A van more than 200 m from its planned road for 2 pings in a row is flagged off route. Requiring 2 pings ignores single GPS jumps, and a van must come back within 120 m to clear the alert, so alerts do not flicker. |
| **Lost signal** | A van that stops reporting for 30 seconds is flagged offline. |
| **Nearest van** | Click a customer location and FleetPulse returns the 3 closest vans with a Redis `GEOSEARCH` query. |
| **History & report** | Positions, trips and alerts are stored in PostgreSQL: a 60-minute trail per van, plus a 24-hour report of on-time rate, alerts by type and the average time to clear each alert. |

## Architecture

```mermaid
flowchart LR
    SIM["GPS simulator<br/>50 vans · real Delhi roads<br/>jams, breakdowns, detours, GPS loss"] -- "POST /api/pings<br/>(every 2 s per van)" --> API
    subgraph API["Go API server"]
        ING["Ingest + validation"] --> ENG["Fleet engine<br/>route matching · ETA · alert rules"]
        ENG --> HUB["WebSocket hub<br/>sends only changed vans, every 1 s"]
    end
    ENG -- "pipelined writes every 0.5 s" --> R[("Redis<br/>latest positions · GEO index")]
    ENG -- "COPY batches every 10 s · alerts · trips" --> P[("PostgreSQL<br/>history · alerts · trips")]
    HUB -- "WebSocket" --> UI["React + Leaflet dashboard"]
    UI -- "REST: trip, history, nearest van, report" --> API
```

Design choices:
- **The ingest path never waits on a database.** A ping updates in-memory state and returns. Redis and PostgreSQL are written in batches by background loops, so a slow database cannot slow ingest down.
- **The WebSocket sends only what changed** since the last tick, so message size grows with fleet activity, not fleet size. A dashboard that falls behind is disconnected instead of slowing down every other dashboard.
- **History is sampled** (one position per van every 10 s) and kept for 24 hours, which keeps a free-tier database small.
- **Route matching searches a window** of segments around the van's last match, so it stays fast on long routes and does not snap to a far part of a route that loops back on itself.

## Load test

`cmd/loadtest` sends pings at fixed target rates (open loop, so a slow server cannot hide its latency) from 2,000 virtual vans.

Results on a Windows laptop (API, PostgreSQL and Redis in Docker; 20 s per step):

| Target pings/s | Achieved pings/s | Errors | p50 (ms) | p95 (ms) | p99 (ms) |
|---:|---:|---:|---:|---:|---:|
| 1,000 | 1,000 | 0 | 0.50 | 0.65 | 1.18 |
| 2,500 | 2,500 | 0 | 0.54 | 1.07 | 1.64 |
| 5,000 | 4,999 | 0 | 0.56 | 0.76 | 1.27 |
| 10,000 | 9,998 | 0 | 0.53 | 1.22 | 1.73 |

**About 370,000 pings with 0 errors, and p99 under 2 ms at 10,000 pings/s.** That is 200× the load of the 50-van demo fleet (25 pings/s), or roughly 20,000 vans pinging every 2 seconds.

## API

| Method | Path | Purpose |
|---|---|---|
| POST | `/api/pings` | One ping or an array of up to 1,000 (`X-API-Key` if `INGEST_KEY` is set) |
| POST | `/api/trips` | Start a trip: route, stops, planned duration |
| GET | `/api/vehicles?status=delayed` | All vans, optionally filtered by status |
| GET | `/api/vehicles/near?lat=&lng=&km=&limit=` | Nearest vans (Redis GEOSEARCH) |
| GET | `/api/vehicles/{id}/trip` | Planned route and stops |
| GET | `/api/vehicles/{id}/history?minutes=60` | Driven path from PostgreSQL |
| GET | `/api/alerts?limit=50` | Latest alerts |
| GET | `/api/stats` | Throughput, latency percentiles, fleet summary |
| GET | `/api/report` | 24-hour report |
| GET | `/ws` | Live stream: snapshot, then updates every second |

## Tech stack

Go (net/http, gorilla/websocket) · Redis (GEO) · PostgreSQL (COPY) · React · Leaflet · OSRM / OpenStreetMap · Docker · GitHub Actions · Railway · Vercel

## Run locally

Needs Go 1.27+, Node 20+ and Docker.

```bash
# 1. Build real Delhi road routes (OSRM, about 1 minute)
cd backend
go run ./cmd/routes

# 2. Start PostgreSQL + Redis + API with 50 simulated vans
cd ..
docker compose up --build

# 3. Start the dashboard (new terminal) -> http://localhost:5173
cd frontend
npm install
npm run dev

# 4. Load test (new terminal)
cd backend
go run ./cmd/loadtest -url http://localhost:8080 -rates 1000,2500,5000,10000 -step 20s -out loadtest_results.md
```

Run the tests: `cd backend && go test -race ./...`

## Project structure

```
backend/
  cmd/server/      API server (can also run the simulator inside: SIMULATE=50)
  cmd/simulator/   stand-alone GPS simulator
  cmd/loadtest/    throughput and latency test
  cmd/routes/      builds delhi_routes.json from OSRM
  internal/geo/    distances, route projection
  internal/fleet/  live state, ETA, alert rules (+ tests)
  internal/api/    HTTP, WebSocket hub, metrics (+ tests)
  internal/store/  Redis / memory live store
  internal/db/     PostgreSQL: trips, positions, alerts
  internal/sim/    simulator and Delhi routes
frontend/          React + Leaflet dashboard
docker-compose.yml
.github/workflows/ci.yml
```

## Limitations

- The vans are simulated. The roads are real (OpenStreetMap via OSRM), but traffic, breakdowns and detours are generated.
- The simulator runs at 3× real time so movement is easy to see, so delay minutes on the dashboard are compressed too.
- One API instance holds the live state. Running several would need Redis pub/sub to share updates.

## Author

**Sanjay Nalluri**
B.Tech (Hons.) Industrial & Systems Engineering, IIT Kharagpur
GitHub: [SanjayNalluri](https://github.com/SanjayNalluri)
