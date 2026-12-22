<script>
  import { onMount, onDestroy } from 'svelte'
  import { Download, Trash2, MapPin, RefreshCw, Clock } from '@lucide/svelte'
  import { i18n } from '../i18n.svelte.js'
  import RadioMap from './RadioMap.svelte'
  import { aggregateGeoEntities, getEntityKey } from '../utils/radioGeo.js'

  let records = $state([])
  let filterDecoder = $state('all')
  let timeWindow = $state('all') // '5m' | '15m' | '1h' | 'all'
  let selectedRec = $state(null)
  let selectedEntityKey = $state(null)
  let observer = $state({ lat: 36.028, lon: 139.533 })

  const TIME_WINDOWS = [
    ['5m', '5m', 5 * 60 * 1000],
    ['15m', '15m', 15 * 60 * 1000],
    ['1h', '1h', 60 * 60 * 1000],
    ['all', 'All', 0]
  ]

  const timeWindowMs = $derived(
    TIME_WINDOWS.find(([id]) => id === timeWindow)?.[2] ?? 0
  )

  const filteredRecords = $derived(
    filterDecoder === 'all' ? records : records.filter((r) => r.decoder_id === filterDecoder)
  )

  const geoEntities = $derived(
    aggregateGeoEntities(filteredRecords, observer, timeWindowMs)
  )

  const geoPointCount = $derived(
    geoEntities.reduce((acc, e) => acc + e.count, 0)
  )

  async function loadAll() {
    if (!window.go?.main?.App) return
    try {
      const [recs, cfg] = await Promise.all([
        window.go.main.App.GetDecodedRecords?.('', 500),
        window.go.main.App.GetConfig?.()
      ])
      if (Array.isArray(recs)) records = recs
      if (cfg && typeof cfg.observer_lat === 'number' && typeof cfg.observer_lon === 'number') {
        observer = { lat: cfg.observer_lat, lon: cfg.observer_lon }
      }
    } catch (err) {
      console.error('Failed to load decoded records:', err)
    }
  }

  function handleSelectRow(rec) {
    selectedRec = rec
    selectedEntityKey = rec?.has_loc ? getEntityKey(rec) : null
  }

  function handleSelectEntity(ent) {
    if (!ent) return
    selectedEntityKey = ent.key
    selectedRec = ent.latest
  }

  onMount(async () => {
    await loadAll()
    if (window.runtime?.EventsOn) {
      window.runtime.EventsOn('decoded_record', (rec) => {
        if (!rec) return
        records = [rec, ...records].slice(0, 500)
      })
    }
  })

  onDestroy(() => {
    if (window.runtime?.EventsOff) {
      window.runtime.EventsOff('decoded_record')
    }
  })

  async function exportData(format) {
    if (!window.go?.main?.App?.ExportDecodedRecords) return
    const dec = filterDecoder === 'all' ? '' : filterDecoder
    const text = await window.go.main.App.ExportDecodedRecords(dec, format)
    const blob = new Blob([text], { type: format === 'csv' ? 'text/csv;charset=utf-8' : 'application/json' })
    const url = URL.createObjectURL(blob)
    const a = document.createElement('a')
    a.href = url
    a.download = `twnoaa_decoded_${dec || 'all'}.${format}`
    a.click()
    URL.revokeObjectURL(url)
  }

  async function clearData() {
    if (!window.go?.main?.App?.ClearDecodedRecords) return
    const dec = filterDecoder === 'all' ? '' : filterDecoder
    await window.go.main.App.ClearDecodedRecords(dec)
    selectedRec = null
    selectedEntityKey = null
    await loadAll()
  }

  function formatTime(ts) {
    if (!ts) return '-'
    const d = new Date(ts)
    if (isNaN(d.getTime())) return '-'
    return d.toLocaleTimeString(i18n.currentLocale === 'ja' ? 'ja-JP' : 'en-US')
  }
</script>

<div class="flex flex-col gap-3 h-full overflow-hidden">
  <!-- Toolbar -->
  <div class="flex flex-wrap items-center justify-between gap-2 bg-slate-900/80 border border-slate-800 rounded-xl px-3 py-2 shrink-0">
    <div class="flex flex-wrap items-center gap-2">
      <div class="flex items-center gap-1">
        {#each [['all', 'All'], ['adsb', 'ADS-B'], ['aprs_terrestrial', 'APRS']] as [id, label]}
          <button
            onclick={() => filterDecoder = id}
            class="px-2.5 py-1 rounded-lg text-[11px] font-semibold cursor-pointer transition-colors
              {filterDecoder === id ? 'bg-cyan-600 text-white' : 'bg-slate-800 text-slate-300 hover:bg-slate-700'}"
          >
            {label}
          </button>
        {/each}
      </div>

      <div class="flex items-center gap-1 bg-slate-950/70 border border-slate-800 rounded-lg p-0.5">
        <Clock class="w-3 h-3 text-slate-400 ml-1" />
        {#each TIME_WINDOWS as [id, label]}
          <button
            onclick={() => timeWindow = id}
            class="px-2 py-0.5 rounded text-[10px] font-semibold cursor-pointer transition-colors
              {timeWindow === id ? 'bg-slate-700 text-cyan-300' : 'text-slate-400 hover:text-slate-200'}"
          >
            {label}
          </button>
        {/each}
      </div>

      <span class="text-[11px] font-mono text-slate-400">
        {geoEntities.length} entities / {filteredRecords.length} records
      </span>
    </div>

    <div class="flex items-center gap-1.5">
      <button onclick={loadAll} class="px-2.5 py-1 rounded-lg bg-slate-800 hover:bg-slate-700 text-slate-200 text-[11px] font-semibold flex items-center gap-1 cursor-pointer" title="Refresh">
        <RefreshCw class="w-3 h-3" />
      </button>
      <button
        onclick={() => exportData('json')}
        disabled={filteredRecords.length === 0}
        title={filteredRecords.length === 0 ? 'No records to export' : 'Export JSON'}
        class="px-2.5 py-1 rounded-lg bg-slate-800 hover:bg-slate-700 disabled:opacity-35 disabled:cursor-not-allowed disabled:hover:bg-slate-800 text-cyan-300 text-[11px] font-semibold flex items-center gap-1 cursor-pointer"
      >
        <Download class="w-3 h-3" /> JSON
      </button>
      <button
        onclick={() => exportData('csv')}
        disabled={filteredRecords.length === 0}
        title={filteredRecords.length === 0 ? 'No records to export' : 'Export CSV'}
        class="px-2.5 py-1 rounded-lg bg-slate-800 hover:bg-slate-700 disabled:opacity-35 disabled:cursor-not-allowed disabled:hover:bg-slate-800 text-emerald-300 text-[11px] font-semibold flex items-center gap-1 cursor-pointer"
      >
        <Download class="w-3 h-3" /> CSV
      </button>
      <button
        onclick={clearData}
        disabled={filteredRecords.length === 0}
        title={filteredRecords.length === 0 ? 'No records to delete' : (i18n.currentLocale === 'ja' ? 'データ化ログを削除' : 'Delete decoded records')}
        class="px-2.5 py-1 rounded-lg bg-rose-950/60 hover:bg-rose-900/80 disabled:opacity-35 disabled:cursor-not-allowed disabled:hover:bg-rose-950/60 text-rose-300 text-[11px] font-semibold flex items-center gap-1 cursor-pointer"
      >
        <Trash2 class="w-3 h-3" />
      </button>
    </div>
  </div>

  <!-- Split View: MapLibre Map + List & JSON Detail -->
  <div class="flex-1 grid grid-cols-1 lg:grid-cols-12 gap-3 min-h-0 overflow-hidden">
    <!-- Left: Observer-centered MapLibre GL RadioMap -->
    <div class="lg:col-span-6 bg-slate-900/70 border border-slate-800 rounded-xl p-2 flex flex-col min-h-[280px]">
      <div class="flex items-center justify-between gap-2 text-[11px] font-semibold text-slate-300 px-1 pb-1.5">
        <span class="flex items-center gap-1.5">
          <MapPin class="w-3.5 h-3.5 text-cyan-400" />
          {i18n.t('scanner.geoPlotTitle')} ({geoEntities.length} / {geoPointCount})
        </span>
        {#if selectedEntityKey}
          <button
            onclick={() => { selectedEntityKey = null }}
            class="text-[10px] text-cyan-400 hover:text-cyan-300 cursor-pointer"
          >
            {i18n.currentLocale === 'ja' ? '選択解除' : 'Clear'}
          </button>
        {/if}
      </div>
      <div class="flex-1 w-full min-h-[240px]">
        <RadioMap
          entities={geoEntities}
          {observer}
          {selectedEntityKey}
          onSelectEntity={handleSelectEntity}
        />
      </div>
    </div>

    <!-- Right: Records list & JSON detail -->
    <div class="lg:col-span-6 flex flex-col gap-2 min-h-0 overflow-hidden">
      <div class="flex-1 bg-slate-900/70 border border-slate-800 rounded-xl overflow-auto">
        <table class="w-full text-left border-collapse text-xs">
          <thead class="sticky top-0 bg-slate-900/95 border-b border-slate-800 text-[11px] text-slate-400">
            <tr>
              <th class="px-2.5 py-1.5 font-semibold">Time</th>
              <th class="px-2.5 py-1.5 font-semibold">Decoder</th>
              <th class="px-2.5 py-1.5 font-semibold">Entity</th>
              <th class="px-2.5 py-1.5 font-semibold">Summary</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-800/60">
            {#if filteredRecords.length === 0}
              <tr>
                <td colspan="4" class="px-4 py-8 text-center text-slate-500 text-xs">
                  {i18n.t('scanner.noDecodedRecords')}
                </td>
              </tr>
            {/if}
            {#each filteredRecords as r (r.id)}
              {@const rowKey = getEntityKey(r)}
              {@const isActive = selectedRec?.id === r.id || (selectedEntityKey && selectedEntityKey === rowKey)}
              <tr
                onclick={() => handleSelectRow(r)}
                class="cursor-pointer transition-colors {selectedRec?.id === r.id ? 'bg-cyan-900/45' : isActive ? 'bg-cyan-950/35' : 'hover:bg-slate-800/40'}"
              >
                <td class="px-2.5 py-1.5 font-mono text-[11px] text-slate-400 whitespace-nowrap">{formatTime(r.timestamp)}</td>
                <td class="px-2.5 py-1.5">
                  <span class="px-1.5 py-0.5 rounded text-[10px] font-bold {r.decoder_id === 'adsb' ? 'bg-sky-500/20 text-sky-300' : 'bg-emerald-500/20 text-emerald-300'}">
                    {r.decoder_id === 'adsb' ? 'ADS-B' : 'APRS'}
                  </span>
                </td>
                <td class="px-2.5 py-1.5 font-mono text-slate-200 whitespace-nowrap">{r.payload?.callsign?.trim() || r.entity_id || '-'}</td>
                <td class="px-2.5 py-1.5 text-slate-300 truncate max-w-xs">{r.summary}</td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>

      {#if selectedRec}
        <div class="h-36 bg-slate-950 border border-slate-800 rounded-xl p-2.5 overflow-auto shrink-0">
          <div class="text-[10px] font-semibold text-slate-400 mb-1">JSON Payload — {selectedRec.payload?.callsign?.trim() || selectedRec.entity_id}</div>
          <pre class="text-[10px] font-mono text-cyan-200 whitespace-pre-wrap">{JSON.stringify(selectedRec, null, 2)}</pre>
        </div>
      {/if}
    </div>
  </div>
</div>
