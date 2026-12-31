import { useEffect, useRef, useState } from 'react'

export const API_URL = (import.meta.env.VITE_API_URL || 'http://localhost:8080').replace(/\/$/, '')
const WS_URL = API_URL.replace(/^http/, 'ws') + '/ws'

// useFleet keeps a live copy of the fleet from the WebSocket stream:
// a full snapshot on connect, then only the vehicles that changed.
export function useFleet() {
  const [vehicles, setVehicles] = useState({})
  const [alerts, setAlerts] = useState([])
  const [stats, setStats] = useState(null)
  const [conn, setConn] = useState({ state: 'connecting', lagMs: null, at: null })
  const retry = useRef(0)

  useEffect(() => {
    let ws
    let stopped = false
    let timer

    const connect = () => {
      ws = new WebSocket(WS_URL)
      ws.onopen = () => {
        retry.current = 0
        setConn((c) => ({ ...c, state: 'live' }))
      }
      ws.onmessage = (ev) => {
        const msg = JSON.parse(ev.data)
        const now = Date.now()
        if (msg.type === 'snapshot') {
          const all = {}
          for (const v of msg.vehicles || []) all[v.vehicle_id] = v
          setVehicles(all)
          setAlerts(msg.recent || [])
        } else {
          if (msg.vehicles?.length) {
            setVehicles((prev) => {
              const next = { ...prev }
              for (const v of msg.vehicles) next[v.vehicle_id] = v
              // drop vans that have gone silent for 3 minutes
              for (const id in next) {
                if (now - new Date(next[id].last_seen).getTime() > 180000) delete next[id]
              }
              return next
            })
          }
          if (msg.alerts?.length) {
            setAlerts((prev) => {
              const byId = new Map(prev.map((a) => [a.id, a]))
              for (const ev2 of msg.alerts) byId.set(ev2.Alert.id, ev2.Alert)
              return [...byId.values()].sort((a, b) => new Date(b.raised_at) - new Date(a.raised_at)).slice(0, 200)
            })
          }
        }
        setStats(msg.stats)
        setConn({ state: 'live', lagMs: Math.max(0, now - new Date(msg.sent_at).getTime()), at: now })
      }
      ws.onclose = () => {
        if (stopped) return
        setConn((c) => ({ ...c, state: 'reconnecting' }))
        const wait = Math.min(15000, 1000 * 2 ** retry.current++)
        timer = setTimeout(connect, wait)
      }
      ws.onerror = () => ws.close()
    }
    connect()
    return () => {
      stopped = true
      clearTimeout(timer)
      ws?.close()
    }
  }, [])

  return { vehicles, alerts, stats, conn }
}

export async function getJSON(path) {
  const r = await fetch(API_URL + path)
  if (!r.ok) throw new Error(`${path}: ${r.status}`)
  return r.json()
}
