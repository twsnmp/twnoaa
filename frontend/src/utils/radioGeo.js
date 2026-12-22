const EARTH_RADIUS_KM = 6371.0
const DEG2RAD = Math.PI / 180
const RAD2DEG = 180 / Math.PI

export function isValidCoord(lat, lon) {
  return (
    typeof lat === 'number' &&
    typeof lon === 'number' &&
    Number.isFinite(lat) &&
    Number.isFinite(lon) &&
    lat >= -90 &&
    lat <= 90 &&
    lon >= -180 &&
    lon <= 180
  )
}

export function haversineKm(lat1, lon1, lat2, lon2) {
  const dLat = (lat2 - lat1) * DEG2RAD
  const dLon = (lon2 - lon1) * DEG2RAD
  const a =
    Math.sin(dLat / 2) * Math.sin(dLat / 2) +
    Math.cos(lat1 * DEG2RAD) *
      Math.cos(lat2 * DEG2RAD) *
      Math.sin(dLon / 2) *
      Math.sin(dLon / 2)
  return EARTH_RADIUS_KM * 2 * Math.atan2(Math.sqrt(a), Math.sqrt(1 - a))
}

export function bearingDeg(lat1, lon1, lat2, lon2) {
  const phi1 = lat1 * DEG2RAD
  const phi2 = lat2 * DEG2RAD
  const dLon = (lon2 - lon1) * DEG2RAD
  const y = Math.sin(dLon) * Math.cos(phi2)
  const x =
    Math.cos(phi1) * Math.sin(phi2) -
    Math.sin(phi1) * Math.cos(phi2) * Math.cos(dLon)
  return (Math.atan2(y, x) * RAD2DEG + 360) % 360
}

export function destinationPoint(lat, lon, distanceKm, bearing) {
  const angDist = distanceKm / EARTH_RADIUS_KM
  const brng = bearing * DEG2RAD
  const phi1 = lat * DEG2RAD
  const lam1 = lon * DEG2RAD

  const sinPhi2 =
    Math.sin(phi1) * Math.cos(angDist) +
    Math.cos(phi1) * Math.sin(angDist) * Math.cos(brng)
  const phi2 = Math.asin(Math.max(-1, Math.min(1, sinPhi2)))
  const lam2 =
    lam1 +
    Math.atan2(
      Math.sin(brng) * Math.sin(angDist) * Math.cos(phi1),
      Math.cos(angDist) - Math.sin(phi1) * Math.sin(phi2)
    )

  return [lam2 * RAD2DEG, phi2 * RAD2DEG]
}

export function buildRangeRingGeoJSON(lat, lon, radiiKm = [50, 100, 200, 400]) {
  const lines = []
  const labels = []

  if (!isValidCoord(lat, lon)) {
    return {
      lines: { type: 'FeatureCollection', features: [] },
      labels: { type: 'FeatureCollection', features: [] }
    }
  }

  for (const r of radiiKm) {
    const coords = []
    const steps = 96
    for (let i = 0; i <= steps; i++) {
      const brng = (i / steps) * 360
      coords.push(destinationPoint(lat, lon, r, brng))
    }
    lines.push({
      type: 'Feature',
      properties: { radius_km: r },
      geometry: { type: 'LineString', coordinates: coords }
    })
    labels.push({
      type: 'Feature',
      properties: { label: `${r} km`, radius_km: r },
      geometry: { type: 'Point', coordinates: destinationPoint(lat, lon, r, 0) }
    })
  }

  // Cardinal axis lines up to outer ring
  const maxR = Math.max(...radiiKm, 100)
  for (const [brng, dir] of [
    [0, 'N'],
    [90, 'E'],
    [180, 'S'],
    [270, 'W']
  ]) {
    lines.push({
      type: 'Feature',
      properties: { axis: dir },
      geometry: {
        type: 'LineString',
        coordinates: [
          [lon, lat],
          destinationPoint(lat, lon, maxR, brng)
        ]
      }
    })
    labels.push({
      type: 'Feature',
      properties: { label: dir, axis: dir },
      geometry: {
        type: 'Point',
        coordinates: destinationPoint(lat, lon, maxR * 1.03, brng)
      }
    })
  }

  return {
    lines: { type: 'FeatureCollection', features: lines },
    labels: { type: 'FeatureCollection', features: labels }
  }
}

export function altitudeColor(decoderId, altitudeM) {
  if (decoderId === 'aprs_terrestrial') return '#34d399' // emerald-400
  if (decoderId === 'iss_aprs') return '#f59e0b' // amber-500
  if (decoderId === 'ais') return '#2dd4bf' // teal-400
  if (decoderId === 'radiosonde') return '#fb7185' // rose-400

  // ADS-B altitude bands (meters)
  const alt = typeof altitudeM === 'number' && Number.isFinite(altitudeM) ? altitudeM : 0
  if (alt <= 0) return '#38bdf8' // sky-400 (unknown)
  if (alt < 1500) return '#34d399' // emerald-400 (< ~5,000 ft)
  if (alt < 4500) return '#38bdf8' // sky-400 (5,000 - 15,000 ft)
  if (alt < 9000) return '#60a5fa' // blue-400 (15,000 - 30,000 ft)
  return '#a78bfa' // violet-400 (>= 30,000 ft)
}

export function getEntityKey(rec) {
  const dec = rec?.decoder_id || 'unknown'
  const ent = rec?.entity_id || rec?.id || 'unknown'
  return `${dec}:${ent}`
}

export function resolveEntityLabel(rec) {
  const callsign = rec?.payload?.callsign
  if (typeof callsign === 'string' && callsign.trim()) {
    return callsign.trim()
  }
  return rec?.entity_id || rec?.decoder_id || 'Unknown'
}

export function aggregateGeoEntities(records, observer, maxAgeMs = 0) {
  const now = Date.now()
  const groups = new Map()

  for (const r of records || []) {
    if (!r?.has_loc || !isValidCoord(r.lat, r.lon)) continue
    if (maxAgeMs > 0 && r.timestamp) {
      const ts = new Date(r.timestamp).getTime()
      if (Number.isFinite(ts) && now - ts > maxAgeMs) continue
    }
    const key = getEntityKey(r)
    let list = groups.get(key)
    if (!list) {
      list = []
      groups.set(key, list)
    }
    list.push(r)
  }

  const entities = []
  for (const [key, list] of groups.entries()) {
    // Sort oldest -> newest for trail rendering
    list.sort((a, b) => new Date(a.timestamp).getTime() - new Date(b.timestamp).getTime())
    const latest = list[list.length - 1]

    // Find best non-empty callsign across the group's records
    let label = resolveEntityLabel(latest)
    if (label === latest.entity_id) {
      for (let i = list.length - 2; i >= 0; i--) {
        const cs = list[i]?.payload?.callsign
        if (typeof cs === 'string' && cs.trim()) {
          label = cs.trim()
          break
        }
      }
    }

    // Deduplicate adjacent identical coordinates in trail
    const trail = []
    for (const r of list) {
      const prev = trail[trail.length - 1]
      if (!prev || Math.abs(prev[0] - r.lon) > 1e-6 || Math.abs(prev[1] - r.lat) > 1e-6) {
        trail.push([r.lon, r.lat])
      }
    }

    // Estimate heading from last two distinct points (>= 0.05 km apart)
    let headingDeg = null
    if (typeof latest?.payload?.heading_deg === 'number' && Number.isFinite(latest.payload.heading_deg)) {
      headingDeg = latest.payload.heading_deg
    } else if (trail.length >= 2) {
      const [lon2, lat2] = trail[trail.length - 1]
      for (let i = trail.length - 2; i >= 0; i--) {
        const [lon1, lat1] = trail[i]
        if (haversineKm(lat1, lon1, lat2, lon2) >= 0.05) {
          headingDeg = bearingDeg(lat1, lon1, lat2, lon2)
          break
        }
      }
    }

    const altM =
      typeof latest.altitude_m === 'number' && Number.isFinite(latest.altitude_m)
        ? latest.altitude_m
        : null
    const altFt =
      typeof latest?.payload?.altitude_ft === 'number' && Number.isFinite(latest.payload.altitude_ft)
        ? latest.payload.altitude_ft
        : altM !== null
          ? Math.round(altM / 0.3048)
          : null

    let distanceKm = null
    let bearing = null
    if (observer && isValidCoord(observer.lat, observer.lon)) {
      distanceKm = haversineKm(observer.lat, observer.lon, latest.lat, latest.lon)
      bearing = bearingDeg(observer.lat, observer.lon, latest.lat, latest.lon)
    }

    const latestTs = latest.timestamp ? new Date(latest.timestamp).getTime() : 0
    const ageSec = latestTs > 0 ? Math.max(0, (now - latestTs) / 1000) : 0

    entities.push({
      key,
      decoder_id: latest.decoder_id,
      entity_id: latest.entity_id,
      label,
      latest,
      records: list,
      count: list.length,
      lat: latest.lat,
      lon: latest.lon,
      trail,
      headingDeg,
      altitudeM: altM,
      altitudeFt: altFt,
      distanceKm,
      bearingDeg: bearing,
      ageSec,
      color: altitudeColor(latest.decoder_id, altM)
    })
  }

  // Sort newest first
  entities.sort((a, b) => a.ageSec - b.ageSec)
  return entities
}

export function formatBearingCardinal(deg) {
  if (typeof deg !== 'number' || !Number.isFinite(deg)) return '-'
  const dirs = ['N', 'NE', 'E', 'SE', 'S', 'SW', 'W', 'NW']
  return `${Math.round(deg)}° ${dirs[Math.round(deg / 45) % 8]}`
}
