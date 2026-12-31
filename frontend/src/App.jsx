import { Fragment, useEffect, useMemo, useState } from 'react'
import { MapContainer, TileLayer, CircleMarker, Polyline, Tooltip, useMap, useMapEvents } from 'react-leaflet'
import 'leaflet/dist/leaflet.css'
import { useFleet, getJSON, API_URL } from './useFleet'

export const STATUS = {
  on_time: { label: 'On time', color: '#22c55e' },
  delayed: { label: 'Delayed', color: '#f59e0b' },
  idle: { label: 'Idle', color: '#a855f7' },
  off_route: { label: 'Off route', color: '#ef4444' },
  offline: { label: 'Offline', color: '#64748b' },
  completed: { label: 'Completed', color: '#38bdf8' },
  no_trip: { label: 'No trip', color: '#94a3b8' },
}
const ALERT_LABEL = { delayed: 'Delay', idle: 'Idle', off_route: 'Off route', offline: 'Offline' }
const DELHI = [28.62, 77.17]

const fmt = (n, d = 0) => (n == null || Number.isNaN(n) ? '–' : Number(n).toLocaleString('en-IN', { maximumFractionDigits: d, minimumFractionDigits: d }))
const ago = (t) => {
  const s = Math.max(0, (Date.now() - new Date(t).getTime()) / 1000)
  return s < 60 ? `${Math.round(s)}s ago` : s < 3600 ? `${Math.round(s / 60)}m ago` : `${Math.round(s / 3600)}h ago`
}
const clock = (t) => new Date(t).toLocaleTimeString('en-IN', { hour: '2-digit', minute: '2-digit' })

export default function App() {
  const { vehicles, alerts, stats, conn } = useFleet()
  const [selected, setSelected] = useState(null)
  const [filter, setFilter] = useState('all')
  const [tab, setTab] = useState('alerts')
  const [nearMode, setNearMode] = useState(false)
  const [near, setNear] = useState(null)
  const [, tick] = useState(0)

  useEffect(() => {
    const t = setInterval(() => tick((x) => x + 1), 1000)
    return () => clearInterval(t)
  }, [])

  const list = useMemo(() => Object.values(vehicles), [vehicles])
  const shown = filter === 'all' ? list : list.filter((v) => v.status === filter)
  const counts = useMemo(() => {
    const c = {}
    for (const v of list) c[v.status] = (c[v.status] || 0) + 1
    return c
  }, [list])
  const openAlerts = alerts.filter((a) => !a.resolved_at)
  const sel = selected ? vehicles[selected] : null

  const findNearest = async (latlng) => {
    try {
      const r = await getJSON(`/api/vehicles/near?lat=${latlng.lat}&lng=${latlng.lng}&km=8&limit=3`)
      setNear({ at: latlng, results: r.results, store: r.store })
    } catch {
      setNear({ at: latlng, results: [], store: '?' })
    }
    setNearMode(false)
  }

  return (
    <div className="app">
      <header>
        <div className="brand">
          <span className="logo" />
          <div>
            <h1>FleetPulse</h1>
            <p>Real-time tracking of 50 delivery vans across Delhi · alerts for delays, idling and route deviations</p>
          </div>
        </div>
        <div className={`conn ${conn.state}`}>
          <span className="dot" />
          {conn.state === 'live' ? `Live · updated ${conn.at ? ago(conn.at) : ''}` : conn.state === 'connecting' ? 'Connecting…' : 'Reconnecting…'}
        </div>
      </header>

      <section className="kpis">
        <Kpi label="Vans on the road" value={fmt(list.length)} />
        <Kpi label="On-time rate" value={`${fmt(stats?.fleet?.on_time_pct, 1)}%`} tone="good" />
        <Kpi label="Delayed" value={fmt(counts.delayed || 0)} tone="warn" />
        <Kpi label="Idle" value={fmt(counts.idle || 0)} tone="idle" />
        <Kpi label="Off route" value={fmt(counts.off_route || 0)} tone="bad" />
        <Kpi label="Open alerts" value={fmt(openAlerts.length)} />
        <Kpi label="GPS pings / sec" value={fmt(stats?.ingest?.pings_per_sec, 1)} sub={`${fmt(stats?.ingest?.pings_total)} total`} />
        <Kpi label="Ingest latency p95" value={`${fmt(stats?.ingest?.ingest_p95_ms, 2)} ms`} sub={`stream lag ${fmt(conn.lagMs)} ms`} />
      </section>

      <main>
        <div className="mapwrap">
          <div className="maptools">
            <div className="chips">
              <Chip active={filter === 'all'} onClick={() => setFilter('all')} color="#e2e8f0" label={`All ${list.length}`} />
              {['on_time', 'delayed', 'idle', 'off_route', 'offline', 'completed'].map((s) => (
                <Chip key={s} active={filter === s} onClick={() => setFilter(filter === s ? 'all' : s)} color={STATUS[s].color} label={`${STATUS[s].label} ${counts[s] || 0}`} />
              ))}
            </div>
            <button className={`nearbtn ${nearMode ? 'on' : ''}`} onClick={() => { setNearMode(!nearMode); setNear(null) }}>
              {nearMode ? 'Click a customer location on the map…' : 'Find nearest van'}
            </button>
          </div>
          <MapContainer center={DELHI} zoom={11} className={`map ${nearMode ? 'picking' : ''}`} preferCanvas>
            <TileLayer
              url="https://server.arcgisonline.com/ArcGIS/rest/services/Canvas/World_Dark_Gray_Base/MapServer/tile/{z}/{y}/{x}"
              attribution='Tiles &copy; Esri &mdash; Esri, HERE, Garmin, &copy; OpenStreetMap contributors'
              maxNativeZoom={16}
              maxZoom={18}
            />
            <TileLayer
              url="https://server.arcgisonline.com/ArcGIS/rest/services/Canvas/World_Dark_Gray_Reference/MapServer/tile/{z}/{y}/{x}"
              maxNativeZoom={16}
              maxZoom={18}
            />
            <ClickHandler active={nearMode} onPick={findNearest} />
            {sel && <SelectedRoute vehicle={sel} />}
            {near && <NearResults near={near} onSelect={setSelected} />}
            {shown.map((v) => (
              <CircleMarker
                key={v.vehicle_id}
                center={[v.lat, v.lng]}
                radius={v.vehicle_id === selected ? 9 : 6}
                pathOptions={{ color: v.vehicle_id === selected ? '#fff' : STATUS[v.status]?.color, weight: v.vehicle_id === selected ? 3 : 1.5, fillColor: STATUS[v.status]?.color, fillOpacity: 0.9 }}
                eventHandlers={{ click: () => { setSelected(v.vehicle_id); setTab('vehicle') } }}
              >
                <Tooltip direction="top" offset={[0, -6]}>
                  <b>{v.vehicle_id}</b> · {STATUS[v.status]?.label}
                  <br />
                  {fmt(v.speed_kmh)} km/h · {fmt(v.progress_pct)}% done
                  {v.delay_min > 1 && <> · {fmt(v.delay_min)} min late</>}
                </Tooltip>
              </CircleMarker>
            ))}
          </MapContainer>
          <div className="legend">
            {['on_time', 'delayed', 'idle', 'off_route', 'offline', 'completed'].map((s) => (
              <span key={s}><i style={{ background: STATUS[s].color }} />{STATUS[s].label}</span>
            ))}
          </div>
        </div>

        <aside>
          <nav className="tabs">
            <button className={tab === 'alerts' ? 'on' : ''} onClick={() => setTab('alerts')}>Alerts {openAlerts.length > 0 && <em>{openAlerts.length}</em>}</button>
            <button className={tab === 'fleet' ? 'on' : ''} onClick={() => setTab('fleet')}>Fleet</button>
            <button className={tab === 'vehicle' ? 'on' : ''} onClick={() => setTab('vehicle')}>Vehicle</button>
            <button className={tab === 'system' ? 'on' : ''} onClick={() => setTab('system')}>System</button>
          </nav>
          <div className="panel">
            {tab === 'alerts' && <Alerts alerts={alerts} onSelect={(id) => { setSelected(id); setTab('vehicle') }} />}
            {tab === 'fleet' && <FleetTable list={list} onSelect={(id) => { setSelected(id); setTab('vehicle') }} selected={selected} />}
            {tab === 'vehicle' && <VehicleDetail v={sel} alerts={alerts} />}
            {tab === 'system' && <System stats={stats} conn={conn} />}
          </div>
        </aside>
      </main>
      <footer>
        Built by Sanjay Nalluri · Go · WebSockets · Redis · PostgreSQL · React · Leaflet · API {API_URL.replace(/^https?:\/\//, '')}
      </footer>
    </div>
  )
}

function Kpi({ label, value, sub, tone }) {
  return (
    <div className={`kpi ${tone || ''}`}>
      <span>{label}</span>
      <b>{value}</b>
      {sub && <small>{sub}</small>}
    </div>
  )
}

function Chip({ active, onClick, color, label }) {
  return (
    <button className={`chip ${active ? 'on' : ''}`} onClick={onClick}>
      <i style={{ background: color }} />
      {label}
    </button>
  )
}

function ClickHandler({ active, onPick }) {
  useMapEvents({ click: (e) => active && onPick(e.latlng) })
  return null
}

function SelectedRoute({ vehicle }) {
  const [trip, setTrip] = useState(null)
  const [trail, setTrail] = useState([])
  const map = useMap()
  useEffect(() => {
    let live = true
    getJSON(`/api/vehicles/${vehicle.vehicle_id}/trip`).then((t) => live && setTrip(t)).catch(() => setTrip(null))
    getJSON(`/api/vehicles/${vehicle.vehicle_id}/history?minutes=60`).then((h) => live && setTrail(h)).catch(() => setTrail([]))
    return () => { live = false }
  }, [vehicle.vehicle_id, vehicle.trip_id])
  useEffect(() => {
    if (trip?.route?.length) map.flyToBounds(trip.route.map((p) => [p.lat, p.lng]), { padding: [40, 40], duration: 0.6 })
  }, [trip?.trip_id])
  if (!trip) return null
  return (
    <>
      <Polyline positions={trip.route.map((p) => [p.lat, p.lng])} pathOptions={{ color: '#94a3b8', weight: 4, opacity: 0.55 }} />
      {trail.length > 1 && <Polyline positions={trail.map((p) => [p.lat, p.lng])} pathOptions={{ color: '#38bdf8', weight: 3, dashArray: '4 6' }} />}
      {trip.stops.map((s, i) => (
        <CircleMarker key={i} center={[s.point.lat, s.point.lng]} radius={5} pathOptions={{ color: '#fff', weight: 2, fillColor: i < vehicle.stops_done ? '#22c55e' : '#0b1220', fillOpacity: 1 }}>
          <Tooltip>{s.name} {i < vehicle.stops_done ? '✓ delivered' : ''}</Tooltip>
        </CircleMarker>
      ))}
      <CircleMarker center={[trip.route[0].lat, trip.route[0].lng]} radius={8} pathOptions={{ color: '#fbbf24', weight: 3, fillColor: '#0b1220', fillOpacity: 1 }}>
        <Tooltip>Depot · {trip.depot}</Tooltip>
      </CircleMarker>
    </>
  )
}

function NearResults({ near, onSelect }) {
  return (
    <>
      <CircleMarker center={near.at} radius={8} pathOptions={{ color: '#fff', weight: 2, fillColor: '#e11d48', fillOpacity: 1 }}>
        <Tooltip permanent direction="top" offset={[0, -8]}>
          Customer · {near.results.length ? `nearest ${near.results[0].vehicle_id} (${fmt(near.results[0].dist_km, 2)} km)` : 'no van within 8 km'}
        </Tooltip>
      </CircleMarker>
      {near.results.map((r, i) => (
        <Polyline key={r.vehicle_id} positions={[near.at, [r.lat, r.lng]]} pathOptions={{ color: i === 0 ? '#e11d48' : '#fda4af', weight: i === 0 ? 3 : 1.5, dashArray: '6 6' }} eventHandlers={{ click: () => onSelect(r.vehicle_id) }} />
      ))}
    </>
  )
}

function Alerts({ alerts, onSelect }) {
  if (!alerts.length) return <p className="empty">No alerts yet. They appear here the moment a van is late, stuck or leaves its route.</p>
  return (
    <ul className="alerts">
      {alerts.map((a) => (
        <li key={a.id} className={a.resolved_at ? 'resolved' : ''} onClick={() => onSelect(a.vehicle_id)}>
          <span className={`tag ${a.type}`}>{ALERT_LABEL[a.type]}</span>
          <div>
            <b>{a.vehicle_id}</b> {a.message}
            <small>
              raised {clock(a.raised_at)}
              {a.resolved_at ? ` · resolved after ${fmt((new Date(a.resolved_at) - new Date(a.raised_at)) / 60000, 1)} min` : ` · open for ${ago(a.raised_at).replace(' ago', '')}`}
            </small>
          </div>
        </li>
      ))}
    </ul>
  )
}

function FleetTable({ list, onSelect, selected }) {
  const rows = [...list].sort((a, b) => (b.delay_min || 0) - (a.delay_min || 0))
  return (
    <table className="fleet">
      <thead>
        <tr><th>Van</th><th>Status</th><th>Done</th><th>Delay</th><th>km/h</th></tr>
      </thead>
      <tbody>
        {rows.map((v) => (
          <tr key={v.vehicle_id} onClick={() => onSelect(v.vehicle_id)} className={v.vehicle_id === selected ? 'sel' : ''}>
            <td>{v.vehicle_id}</td>
            <td><i className="sdot" style={{ background: STATUS[v.status]?.color }} />{STATUS[v.status]?.label}</td>
            <td>{fmt(v.progress_pct)}%</td>
            <td className={v.delay_min > 5 ? 'late' : ''}>{v.delay_min > 0 ? `+${fmt(v.delay_min, 1)}m` : `${fmt(v.delay_min, 1)}m`}</td>
            <td>{fmt(v.speed_kmh)}</td>
          </tr>
        ))}
      </tbody>
    </table>
  )
}

function VehicleDetail({ v, alerts }) {
  if (!v) return <p className="empty">Click a van on the map to see its route, stops, ETA and alerts.</p>
  const mine = alerts.filter((a) => a.vehicle_id === v.vehicle_id).slice(0, 6)
  return (
    <div className="detail">
      <h2><i className="sdot" style={{ background: STATUS[v.status]?.color }} />{v.vehicle_id}</h2>
      <p className="muted">{v.depot} depot · trip {v.trip_id || '–'}</p>
      <div className="bar"><div style={{ width: `${Math.min(100, v.progress_pct)}%`, background: STATUS[v.status]?.color }} /></div>
      <dl>
        <dt>Status</dt><dd>{STATUS[v.status]?.label}</dd>
        <dt>Progress</dt><dd>{fmt(v.progress_pct)}% · {fmt(v.remaining_km, 1)} km left</dd>
        <dt>Stops</dt><dd>{v.stops_done} of {v.stops_total} delivered</dd>
        <dt>Speed</dt><dd>{fmt(v.speed_kmh)} km/h</dd>
        <dt>Planned finish</dt><dd>{v.planned_end && !v.planned_end.startsWith('0001') ? clock(v.planned_end) : '–'}</dd>
        <dt>Predicted ETA</dt><dd>{v.eta && !v.eta.startsWith('0001') ? clock(v.eta) : '–'}</dd>
        <dt>Delay</dt><dd className={v.delay_min > 5 ? 'late' : ''}>{fmt(v.delay_min, 1)} min</dd>
        <dt>From route</dt><dd>{fmt(v.off_route_m)} m</dd>
        <dt>Last ping</dt><dd>{ago(v.last_seen)}</dd>
      </dl>
      <h3>Recent alerts</h3>
      {mine.length ? (
        <ul className="mini">{mine.map((a) => <li key={a.id}><span className={`tag ${a.type}`}>{ALERT_LABEL[a.type]}</span>{a.message}{a.resolved_at ? ' · resolved' : ''}</li>)}</ul>
      ) : <p className="muted">None for this van.</p>}
    </div>
  )
}

function System({ stats, conn }) {
  const [report, setReport] = useState(null)
  useEffect(() => {
    getJSON('/api/report').then(setReport).catch(() => setReport(null))
  }, [])
  if (!stats) return <p className="empty">Waiting for data…</p>
  const i = stats.ingest
  return (
    <div className="detail">
      <h3>Ingest pipeline</h3>
      <dl>
        <dt>Pings received</dt><dd>{fmt(i.pings_total)}</dd>
        <dt>Rejected (invalid)</dt><dd>{fmt(i.pings_rejected)}</dd>
        <dt>Throughput</dt><dd>{fmt(i.pings_per_sec, 1)}/s (peak {fmt(i.peak_pings_per_sec)}/s)</dd>
        <dt>Latency p50 / p95 / p99</dt><dd>{fmt(i.ingest_p50_ms, 2)} / {fmt(i.ingest_p95_ms, 2)} / {fmt(i.ingest_p99_ms, 2)} ms</dd>
        <dt>Dashboard stream lag</dt><dd>{fmt(conn.lagMs)} ms</dd>
        <dt>Live dashboards</dt><dd>{stats.ws_clients}</dd>
        <dt>Live store</dt><dd>{stats.store}</dd>
        <dt>History database</dt><dd>{stats.database ? 'PostgreSQL' : 'off'}</dd>
        <dt>Uptime</dt><dd>{fmt(i.uptime_sec / 3600, 1)} h</dd>
      </dl>
      {report && (
        <>
          <h3>Last 24 hours</h3>
          <dl>
            <dt>Trips completed</dt><dd>{fmt(report.trips_finished)}</dd>
            <dt>On time (≤ 5 min late)</dt><dd>{report.trips_finished ? `${fmt(report.on_time_pct, 1)}%` : '–'}</dd>
            <dt>Average delay</dt><dd>{report.trips_finished ? `${fmt(report.avg_delay_min, 1)} min` : '–'}</dd>
            {Object.entries(report.alerts_by_type).map(([k, n]) => (
              <Fragment key={k}><dt>{ALERT_LABEL[k]} alerts</dt><dd>{n} · avg {fmt(report.avg_resolve_min[k], 1)} min to clear</dd></Fragment>
            ))}
            <dt>Positions stored</dt><dd>{fmt(report.positions_stored)}</dd>
          </dl>
        </>
      )}
    </div>
  )
}
