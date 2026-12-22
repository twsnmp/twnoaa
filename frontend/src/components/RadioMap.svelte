<script>
  import { onMount, onDestroy } from 'svelte'
  import * as maplibregl from 'maplibre-gl'
  import 'maplibre-gl/dist/maplibre-gl.css'
  import { Crosshair, Maximize2, Eye } from '@lucide/svelte'
  import { i18n } from '../i18n.svelte.js'
  import {
    buildRangeRingGeoJSON,
    formatBearingCardinal,
    isValidCoord
  } from '../utils/radioGeo.js'

  let {
    entities = [],
    observer = { lat: 35.68, lon: 139.76 },
    selectedEntityKey = null,
    onSelectEntity = () => {}
  } = $props()

  let mapEl = $state(null)
  let map = null
  let mapLoaded = $state(false)
  let basemap = $state('osm') // 'osm' | 'gsi' | 'offline'
  let darkTiles = $state(true)
  let showTrails = $state(true)
  let showLabels = $state(true)
  let showRings = $state(true)
  let entityMarkers = new Map()
  let observerMarker = null
  let popup = null
  let hasAutoFitted = false
  let lastCenteredSelectedKey = null

  function createPlaneSVG(color, headingDeg, selected) {
    const rot = typeof headingDeg === 'number' && Number.isFinite(headingDeg) ? headingDeg : 0
    const stroke = selected ? '#ffffff' : '#020617'
    const sw = selected ? 1.8 : 1
    return `
      <svg viewBox="0 0 24 24" width="${selected ? 26 : 22}" height="${selected ? 26 : 22}"
           style="transform: rotate(${rot}deg); filter: drop-shadow(0 0 ${selected ? '6px' : '3px'} ${color}); transition: transform 0.2s ease;">
        <path d="M12 2 L14 8.5 L21 13 L21 15 L14 13 L13.5 18.5 L16 20.5 L16 22 L12 20.5 L8 22 L8 20.5 L10.5 18.5 L10 13 L3 15 L3 13 L10 8.5 Z"
              fill="${color}" stroke="${stroke}" stroke-width="${sw}" stroke-linejoin="round" />
      </svg>`
  }

  function createPointMarkerSVG(color, decoderId, selected) {
    const size = selected ? 18 : 14
    const stroke = selected ? '#ffffff' : '#020617'
    if (decoderId === 'aprs_terrestrial' || decoderId === 'iss_aprs') {
      return `
        <svg viewBox="0 0 20 20" width="${size}" height="${size}"
             style="filter: drop-shadow(0 0 ${selected ? '6px' : '3px'} ${color});">
          <polygon points="10,2 18,10 10,18 2,10" fill="${color}" stroke="${stroke}" stroke-width="1.8" />
        </svg>`
    }
    return `
      <svg viewBox="0 0 20 20" width="${size}" height="${size}"
           style="filter: drop-shadow(0 0 ${selected ? '6px' : '3px'} ${color});">
        <circle cx="10" cy="10" r="6.5" fill="${color}" stroke="${stroke}" stroke-width="1.8" />
      </svg>`
  }

  function buildMarkerContent(ent, selected) {
    const wrap = document.createElement('div')
    wrap.className = 'radio-marker-wrap'
    wrap.style.display = 'flex'
    wrap.style.flexDirection = 'column'
    wrap.style.alignItems = 'center'
    wrap.style.cursor = 'pointer'
    wrap.style.userSelect = 'none'

    const iconEl = document.createElement('div')
    iconEl.style.display = 'flex'
    iconEl.style.alignItems = 'center'
    iconEl.style.justifyContent = 'center'
    iconEl.innerHTML =
      ent.decoder_id === 'adsb'
        ? createPlaneSVG(ent.color, ent.headingDeg, selected)
        : createPointMarkerSVG(ent.color, ent.decoder_id, selected)
    wrap.appendChild(iconEl)

    if (showLabels || selected) {
      const labelEl = document.createElement('div')
      labelEl.textContent = ent.label
      labelEl.style.marginTop = '1px'
      labelEl.style.padding = '1px 4px'
      labelEl.style.borderRadius = '3px'
      labelEl.style.fontSize = '10px'
      labelEl.style.fontFamily = 'ui-monospace, SFMono-Regular, Menlo, monospace'
      labelEl.style.fontWeight = selected ? '700' : '600'
      labelEl.style.lineHeight = '1.2'
      labelEl.style.whiteSpace = 'nowrap'
      labelEl.style.color = selected ? '#ffffff' : '#e2e8f0'
      labelEl.style.background = selected ? 'rgba(8, 145, 178, 0.92)' : 'rgba(2, 6, 23, 0.82)'
      labelEl.style.border = `1px solid ${selected ? '#67e8f9' : 'rgba(148, 163, 184, 0.35)'}`
      wrap.appendChild(labelEl)
    }

    return wrap
  }

  function escapeHtml(s) {
    return String(s ?? '')
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
  }

  function formatPopupHTML(ent) {
    const typeLabel =
      ent.decoder_id === 'adsb'
        ? 'ADS-B'
        : ent.decoder_id === 'aprs_terrestrial'
          ? 'APRS'
          : ent.decoder_id.toUpperCase()
    const altLine =
      ent.altitudeFt !== null
        ? `<div><span style="color:#94a3b8;">Alt:</span> <b style="color:#e2e8f0;">FL${String(Math.round(ent.altitudeFt / 100)).padStart(3, '0')}</b> (${Math.round(ent.altitudeM)} m)</div>`
        : ''
    const distLine =
      ent.distanceKm !== null
        ? `<div><span style="color:#94a3b8;">Dist:</span> ${ent.distanceKm.toFixed(1)} km / ${formatBearingCardinal(ent.bearingDeg)}</div>`
        : ''
    const hdgLine =
      ent.headingDeg !== null
        ? `<div><span style="color:#94a3b8;">Hdg:</span> ${Math.round(ent.headingDeg)}°</div>`
        : ''
    const comment = ent.latest?.payload?.comment
    const commentLine = comment
      ? `<div style="margin-top:2px;color:#cbd5e1;font-size:10px;">${escapeHtml(comment)}</div>`
      : ''
    const timeStr = ent.latest?.timestamp
      ? new Date(ent.latest.timestamp).toLocaleTimeString(
          i18n.currentLocale === 'ja' ? 'ja-JP' : 'en-US'
        )
      : '-'

    return `
      <div style="font-family: ui-sans-serif, system-ui, sans-serif; font-size: 11px; color: #f1f5f9; min-width: 170px;">
        <div style="display:flex;align-items:center;justify-content:space-between;gap:8px;margin-bottom:3px;">
          <strong style="color:${ent.color};font-size:12px;font-family:ui-monospace,monospace;">${escapeHtml(ent.label)}</strong>
          <span style="font-size:9px;padding:1px 4px;border-radius:3px;background:rgba(51,65,85,0.8);color:#cbd5e1;">${escapeHtml(typeLabel)}</span>
        </div>
        ${ent.entity_id !== ent.label ? `<div style="color:#94a3b8;font-size:10px;font-family:ui-monospace,monospace;">ID: ${escapeHtml(ent.entity_id)}</div>` : ''}
        ${altLine}
        ${distLine}
        ${hdgLine}
        <div><span style="color:#94a3b8;">Pos:</span> ${ent.lat.toFixed(4)}, ${ent.lon.toFixed(4)}</div>
        <div><span style="color:#94a3b8;">Pts:</span> ${ent.count} · <span style="color:#94a3b8;">Last:</span> ${escapeHtml(timeStr)}</div>
        ${commentLine}
      </div>
    `
  }

  function applyBasemap() {
    if (!map || !mapLoaded) return
    if (map.getLayer('osm-layer')) {
      map.setLayoutProperty('osm-layer', 'visibility', basemap === 'osm' ? 'visible' : 'none')
      map.setPaintProperty('osm-layer', 'raster-brightness-max', darkTiles ? 0.55 : 1.0)
      map.setPaintProperty('osm-layer', 'raster-saturation', darkTiles ? -0.65 : 0.0)
      map.setPaintProperty('osm-layer', 'raster-contrast', darkTiles ? 0.25 : 0.0)
    }
    if (map.getLayer('gsi-layer')) {
      map.setLayoutProperty('gsi-layer', 'visibility', basemap === 'gsi' ? 'visible' : 'none')
      map.setPaintProperty('gsi-layer', 'raster-brightness-max', darkTiles ? 0.55 : 1.0)
      map.setPaintProperty('gsi-layer', 'raster-saturation', darkTiles ? -0.7 : 0.0)
      map.setPaintProperty('gsi-layer', 'raster-contrast', darkTiles ? 0.2 : 0.0)
    }
  }

  function syncObserverAndRings() {
    if (!map || !mapLoaded) return
    if (!isValidCoord(observer.lat, observer.lon)) return

    const ringData = buildRangeRingGeoJSON(observer.lat, observer.lon, [50, 100, 200, 400])
    const ringLineSrc = map.getSource('rings-line-src')
    const ringLabelSrc = map.getSource('rings-label-src')
    if (ringLineSrc) ringLineSrc.setData(ringData.lines)
    if (ringLabelSrc) ringLabelSrc.setData(ringData.labels)

    const vis = showRings ? 'visible' : 'none'
    if (map.getLayer('rings-line')) map.setLayoutProperty('rings-line', 'visibility', vis)
    if (map.getLayer('rings-label')) map.setLayoutProperty('rings-label', 'visibility', vis)

    if (!observerMarker) {
      const el = document.createElement('div')
      el.innerHTML = `
        <svg viewBox="0 0 20 20" width="16" height="16" style="filter:drop-shadow(0 0 5px #f59e0b);">
          <polygon points="10,2 18,10 10,18 2,10" fill="#f59e0b" stroke="#ffffff" stroke-width="1.8" />
        </svg>`
      el.title = `Observer (${observer.lat.toFixed(4)}, ${observer.lon.toFixed(4)})`
      observerMarker = new maplibregl.Marker({ element: el, anchor: 'center' })
        .setLngLat([observer.lon, observer.lat])
        .addTo(map)
    } else {
      observerMarker.setLngLat([observer.lon, observer.lat])
    }
  }

  function syncTrails() {
    if (!map || !mapLoaded) return
    const src = map.getSource('trails-src')
    if (!src) return

    const features = []
    if (showTrails) {
      for (const ent of entities) {
        if (!Array.isArray(ent.trail) || ent.trail.length < 2) continue
        features.push({
          type: 'Feature',
          properties: {
            key: ent.key,
            color: ent.color,
            selected: ent.key === selectedEntityKey ? 1 : 0
          },
          geometry: {
            type: 'LineString',
            coordinates: ent.trail
          }
        })
      }
    }
    src.setData({ type: 'FeatureCollection', features })
  }

  function syncMarkers() {
    if (!map || !mapLoaded) return
    const activeKeys = new Set()

    for (const ent of entities) {
      activeKeys.add(ent.key)
      const selected = ent.key === selectedEntityKey
      const existing = entityMarkers.get(ent.key)

      if (existing) {
        existing.marker.setLngLat([ent.lon, ent.lat])
        const nextSig = `${ent.label}|${ent.color}|${Math.round(ent.headingDeg ?? -1)}|${selected}|${showLabels}`
        if (existing.sig !== nextSig) {
          const nextEl = buildMarkerContent(ent, selected)
          nextEl.addEventListener('click', (e) => {
            e.stopPropagation()
            const cur = entityMarkers.get(ent.key)?.ent || ent
            onSelectEntity(cur)
            showPopupFor(cur)
          })
          nextEl.addEventListener('mouseenter', () => {
            const cur = entityMarkers.get(ent.key)?.ent || ent
            showPopupFor(cur)
          })
          nextEl.addEventListener('mouseleave', () => {
            if (popup && popup._entityKey !== selectedEntityKey) popup.remove()
          })
          existing.marker.remove()
          const marker = new maplibregl.Marker({ element: nextEl, anchor: 'top' })
            .setLngLat([ent.lon, ent.lat])
            .addTo(map)
          entityMarkers.set(ent.key, { marker, sig: nextSig, ent })
        } else {
          existing.ent = ent
        }
      } else {
        const el = buildMarkerContent(ent, selected)
        el.addEventListener('click', (e) => {
          e.stopPropagation()
          const rec = entityMarkers.get(ent.key)?.ent || ent
          onSelectEntity(rec)
          showPopupFor(rec)
        })
        el.addEventListener('mouseenter', () => {
          const rec = entityMarkers.get(ent.key)?.ent || ent
          showPopupFor(rec)
        })
        el.addEventListener('mouseleave', () => {
          if (popup && popup._entityKey !== selectedEntityKey) popup.remove()
        })
        const marker = new maplibregl.Marker({ element: el, anchor: 'top' })
          .setLngLat([ent.lon, ent.lat])
          .addTo(map)
        const sig = `${ent.label}|${ent.color}|${Math.round(ent.headingDeg ?? -1)}|${selected}|${showLabels}`
        entityMarkers.set(ent.key, { marker, sig, ent })
      }
    }

    for (const [key, item] of entityMarkers.entries()) {
      if (!activeKeys.has(key)) {
        item.marker.remove()
        entityMarkers.delete(key)
      }
    }

    if (selectedEntityKey && selectedEntityKey !== lastCenteredSelectedKey) {
      const target = entities.find((e) => e.key === selectedEntityKey)
      if (target) {
        lastCenteredSelectedKey = selectedEntityKey
        showPopupFor(target)
        map.easeTo({ center: [target.lon, target.lat], duration: 400 })
      }
    } else if (!selectedEntityKey) {
      lastCenteredSelectedKey = null
    }
  }

  function showPopupFor(ent) {
    if (!map || !ent) return
    if (!popup) {
      popup = new maplibregl.Popup({
        closeButton: false,
        closeOnClick: false,
        offset: 18,
        className: 'radio-map-popup'
      })
    }
    popup._entityKey = ent.key
    popup.setLngLat([ent.lon, ent.lat]).setHTML(formatPopupHTML(ent)).addTo(map)
  }

  function centerObserver() {
    if (!map || !isValidCoord(observer.lat, observer.lon)) return
    map.easeTo({ center: [observer.lon, observer.lat], zoom: 9, duration: 450 })
  }

  function fitAll() {
    if (!map) return
    const bounds = new maplibregl.LngLatBounds()
    let count = 0
    if (isValidCoord(observer.lat, observer.lon)) {
      bounds.extend([observer.lon, observer.lat])
      count++
    }
    for (const ent of entities) {
      bounds.extend([ent.lon, ent.lat])
      count++
    }
    if (count >= 2) {
      map.fitBounds(bounds, { padding: 48, maxZoom: 11, duration: 450 })
    } else if (count === 1) {
      centerObserver()
    }
  }

  onMount(() => {
    const startLon = isValidCoord(observer.lat, observer.lon) ? observer.lon : 139.76
    const startLat = isValidCoord(observer.lat, observer.lon) ? observer.lat : 35.68

    map = new maplibregl.Map({
      container: mapEl,
      center: [startLon, startLat],
      zoom: 8.5,
      attributionControl: false,
      style: {
        version: 8,
        sources: {
          osm: {
            type: 'raster',
            tiles: [`${window.location.origin}/api/tiles/osm/{z}/{x}/{y}.png`],
            tileSize: 256,
            maxzoom: 19
          },
          gsi: {
            type: 'raster',
            tiles: ['https://cyberjapandata.gsi.go.jp/xyz/pale/{z}/{x}/{y}.png'],
            tileSize: 256,
            maxzoom: 18
          }
        },
        layers: [
          {
            id: 'bg-layer',
            type: 'background',
            paint: { 'background-color': '#020617' }
          },
          {
            id: 'osm-layer',
            type: 'raster',
            source: 'osm',
            layout: { visibility: 'visible' },
            paint: {
              'raster-brightness-max': 0.55,
              'raster-saturation': -0.65,
              'raster-contrast': 0.25
            }
          },
          {
            id: 'gsi-layer',
            type: 'raster',
            source: 'gsi',
            layout: { visibility: 'none' },
            paint: {
              'raster-brightness-max': 0.55,
              'raster-saturation': -0.7,
              'raster-contrast': 0.2
            }
          }
        ]
      }
    })

    map.addControl(new maplibregl.NavigationControl({ showCompass: true }), 'bottom-right')

    map.on('load', () => {
      if (!map) return
      map.addSource('rings-line-src', {
        type: 'geojson',
        data: { type: 'FeatureCollection', features: [] }
      })
      map.addSource('rings-label-src', {
        type: 'geojson',
        data: { type: 'FeatureCollection', features: [] }
      })
      map.addSource('trails-src', {
        type: 'geojson',
        data: { type: 'FeatureCollection', features: [] }
      })

      map.addLayer({
        id: 'rings-line',
        type: 'line',
        source: 'rings-line-src',
        paint: {
          'line-color': ['case', ['has', 'axis'], 'rgba(148,163,184,0.22)', 'rgba(56,189,248,0.32)'],
          'line-width': 1,
          'line-dasharray': [4, 4]
        }
      })

      map.addLayer({
        id: 'rings-label',
        type: 'symbol',
        source: 'rings-label-src',
        layout: {
          'text-field': ['get', 'label'],
          'text-size': 10,
          'text-allow-overlap': true
        },
        paint: {
          'text-color': 'rgba(148,163,184,0.75)',
          'text-halo-color': '#020617',
          'text-halo-width': 1.2
        }
      })

      map.addLayer({
        id: 'trails-line',
        type: 'line',
        source: 'trails-src',
        layout: {
          'line-join': 'round',
          'line-cap': 'round'
        },
        paint: {
          'line-color': ['get', 'color'],
          'line-width': ['case', ['==', ['get', 'selected'], 1], 3.2, 1.8],
          'line-opacity': ['case', ['==', ['get', 'selected'], 1], 0.95, 0.55]
        }
      })

      map.on('click', () => {
        if (popup) popup.remove()
      })

      mapLoaded = true
      applyBasemap()
      syncObserverAndRings()
      syncTrails()
      syncMarkers()
      if (!hasAutoFitted && entities.length > 0) {
        fitAll()
        hasAutoFitted = true
      }
    })
  })

  $effect(() => {
    basemap
    darkTiles
    if (mapLoaded) applyBasemap()
  })

  $effect(() => {
    observer.lat
    observer.lon
    showRings
    if (mapLoaded) syncObserverAndRings()
  })

  $effect(() => {
    entities
    showTrails
    showLabels
    selectedEntityKey
    if (mapLoaded) {
      syncTrails()
      syncMarkers()
      if (!hasAutoFitted && entities.length > 0) {
        fitAll()
        hasAutoFitted = true
      }
    }
  })

  onDestroy(() => {
    for (const item of entityMarkers.values()) {
      item.marker.remove()
    }
    entityMarkers.clear()
    observerMarker?.remove()
    observerMarker = null
    popup?.remove()
    popup = null
    map?.remove()
    map = null
  })
</script>

<div class="relative w-full h-full rounded-lg overflow-hidden bg-slate-950 border border-slate-800/80">
  <div bind:this={mapEl} class="w-full h-full"></div>

  <!-- Top-left controls: Basemap & Dark toggle -->
  <div class="absolute top-2 left-2 z-10 flex flex-wrap items-center gap-1">
    <div class="flex items-center bg-slate-950/85 border border-slate-700/80 rounded-lg p-0.5 backdrop-blur-sm">
      {#each [['osm', 'OSM'], ['gsi', 'GSI'], ['offline', 'Grid']] as [id, label]}
        <button
          onclick={() => basemap = id}
          class="px-1.5 py-0.5 rounded text-[10px] font-semibold cursor-pointer transition-colors
            {basemap === id ? 'bg-cyan-600 text-white' : 'text-slate-300 hover:bg-slate-800'}"
        >
          {label}
        </button>
      {/each}
    </div>

    {#if basemap !== 'offline'}
      <button
        onclick={() => darkTiles = !darkTiles}
        class="px-1.5 py-1 rounded-lg border text-[10px] font-semibold cursor-pointer backdrop-blur-sm flex items-center gap-1
          {darkTiles ? 'bg-slate-900/90 border-cyan-500/40 text-cyan-300' : 'bg-slate-950/85 border-slate-700/80 text-slate-300'}"
        title="Dark Map"
      >
        <Eye class="w-2.5 h-2.5" /> Dark
      </button>
    {/if}
  </div>

  <!-- Top-right controls: Overlay toggles & fit -->
  <div class="absolute top-2 right-2 z-10 flex items-center gap-1">
    <div class="flex items-center bg-slate-950/85 border border-slate-700/80 rounded-lg p-0.5 backdrop-blur-sm">
      <button
        onclick={() => showTrails = !showTrails}
        class="px-1.5 py-0.5 rounded text-[10px] font-semibold cursor-pointer
          {showTrails ? 'bg-slate-700 text-cyan-300' : 'text-slate-500 hover:text-slate-300'}"
        title="Trails"
      >
        Trail
      </button>
      <button
        onclick={() => showLabels = !showLabels}
        class="px-1.5 py-0.5 rounded text-[10px] font-semibold cursor-pointer
          {showLabels ? 'bg-slate-700 text-cyan-300' : 'text-slate-500 hover:text-slate-300'}"
        title="Labels"
      >
        Label
      </button>
      <button
        onclick={() => showRings = !showRings}
        class="px-1.5 py-0.5 rounded text-[10px] font-semibold cursor-pointer
          {showRings ? 'bg-slate-700 text-cyan-300' : 'text-slate-500 hover:text-slate-300'}"
        title="Range Rings"
      >
        Ring
      </button>
    </div>

    <button
      onclick={centerObserver}
      class="p-1 rounded-lg bg-slate-950/85 border border-slate-700/80 text-amber-300 hover:bg-slate-800 cursor-pointer backdrop-blur-sm"
      title={i18n.t('scanner.mapCenterObserver')}
    >
      <Crosshair class="w-3.5 h-3.5" />
    </button>
    <button
      onclick={fitAll}
      class="p-1 rounded-lg bg-slate-950/85 border border-slate-700/80 text-cyan-300 hover:bg-slate-800 cursor-pointer backdrop-blur-sm"
      title={i18n.t('scanner.mapFitAll')}
    >
      <Maximize2 class="w-3.5 h-3.5" />
    </button>
  </div>

  <!-- Bottom-left altitude / type legend -->
  <div class="absolute bottom-2 left-2 z-10 flex flex-wrap items-center gap-2 px-2 py-1 rounded-lg bg-slate-950/85 border border-slate-800/90 text-[9px] text-slate-300 backdrop-blur-sm">
    <span class="flex items-center gap-1"><span class="w-2 h-2 rounded-full bg-emerald-400"></span>&lt;1.5k</span>
    <span class="flex items-center gap-1"><span class="w-2 h-2 rounded-full bg-sky-400"></span>&lt;4.5k</span>
    <span class="flex items-center gap-1"><span class="w-2 h-2 rounded-full bg-blue-400"></span>&lt;9k</span>
    <span class="flex items-center gap-1"><span class="w-2 h-2 rounded-full bg-violet-400"></span>≥9km</span>
    <span class="flex items-center gap-1"><span class="w-2 h-2 rotate-45 bg-emerald-400 inline-block"></span>APRS</span>
    <span class="flex items-center gap-1"><span class="w-2 h-2 rotate-45 bg-amber-500 inline-block"></span>Home</span>
  </div>
</div>

<style>
  :global(.radio-map-popup .maplibregl-popup-content) {
    background: rgba(2, 6, 23, 0.94);
    border: 1px solid rgba(56, 189, 248, 0.45);
    border-radius: 8px;
    padding: 7px 9px;
    box-shadow: 0 8px 24px rgba(0, 0, 0, 0.6);
  }
  :global(.radio-map-popup .maplibregl-popup-tip) {
    border-top-color: rgba(2, 6, 23, 0.94);
    border-bottom-color: rgba(2, 6, 23, 0.94);
  }
</style>
