<script>
  import { onMount, onDestroy } from 'svelte'
  import * as echarts from 'echarts'
  import { Download, Trash2, MapPin, RefreshCw } from '@lucide/svelte'
  import { i18n } from '../i18n.svelte.js'

  let records = $state([])
  let filterDecoder = $state('all')
  let selectedRec = $state(null)
  let chartEl = $state(null)
  let chart = null
  let observer = $state({ lat: 36.028, lon: 139.533 })

  const filteredRecords = $derived(
    filterDecoder === 'all' ? records : records.filter((r) => r.decoder_id === filterDecoder)
  )

  const geoRecords = $derived(filteredRecords.filter((r) => r.has_loc && typeof r.lat === 'number' && typeof r.lon === 'number'))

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
      renderChart()
    } catch (err) {
      console.error('Failed to load decoded records:', err)
    }
  }

  function renderChart() {
    if (!chartEl) return
    if (!chart) {
      chart = echarts.init(chartEl)
    }
    const pts = geoRecords.map((r) => ({
      name: r.entity_id || r.decoder_id,
      value: [r.lon, r.lat, r.altitude_m || 0],
      decoder: r.decoder_id,
      summary: r.summary,
      itemStyle: { color: r.decoder_id === 'adsb' ? '#38bdf8' : '#34d399' }
    }))

    chart.setOption({
      backgroundColor: '#020617',
      tooltip: {
        trigger: 'item',
        formatter: (p) => {
          if (p.seriesName === 'Observer') {
            return `Observer (${observer.lat.toFixed(4)}, ${observer.lon.toFixed(4)})`
          }
          const d = p.data
          return `<b>${d.name}</b><br/>${d.summary || ''}<br/>${d.value[1].toFixed(4)}, ${d.value[0].toFixed(4)}`
        }
      },
      grid: { left: 48, right: 20, top: 24, bottom: 32 },
      xAxis: {
        type: 'value',
        name: 'Lon',
        scale: true,
        nameTextStyle: { color: '#64748b', fontSize: 10 },
        axisLabel: { color: '#64748b', fontSize: 10 },
        splitLine: { lineStyle: { color: '#1e293b' } }
      },
      yAxis: {
        type: 'value',
        name: 'Lat',
        scale: true,
        nameTextStyle: { color: '#64748b', fontSize: 10 },
        axisLabel: { color: '#64748b', fontSize: 10 },
        splitLine: { lineStyle: { color: '#1e293b' } }
      },
      series: [
        {
          name: 'Observer',
          type: 'scatter',
          symbol: 'diamond',
          symbolSize: 12,
          itemStyle: { color: '#f59e0b' },
          data: [[observer.lon, observer.lat]]
        },
        {
          name: 'Targets',
          type: 'scatter',
          symbolSize: 9,
          label: {
            show: true,
            formatter: (p) => p.data.name,
            position: 'top',
            color: '#cbd5e1',
            fontSize: 9
          },
          data: pts
        }
      ]
    })
  }

  $effect(() => {
    geoRecords.length
    filterDecoder
    if (chartEl) renderChart()
  })

  onMount(async () => {
    await loadAll()
    if (window.runtime?.EventsOn) {
      window.runtime.EventsOn('decoded_record', (rec) => {
        if (!rec) return
        records = [rec, ...records].slice(0, 500)
      })
    }
    window.addEventListener('resize', handleResize)
  })

  function handleResize() {
    chart?.resize()
  }

  onDestroy(() => {
    window.removeEventListener('resize', handleResize)
    if (window.runtime?.EventsOff) {
      window.runtime.EventsOff('decoded_record')
    }
    chart?.dispose()
    chart = null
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
    <div class="flex items-center gap-1.5">
      {#each [['all', 'All'], ['adsb', 'ADS-B'], ['aprs_terrestrial', 'APRS']] as [id, label]}
        <button
          onclick={() => filterDecoder = id}
          class="px-2.5 py-1 rounded-lg text-[11px] font-semibold cursor-pointer transition-colors
            {filterDecoder === id ? 'bg-cyan-600 text-white' : 'bg-slate-800 text-slate-300 hover:bg-slate-700'}"
        >
          {label}
        </button>
      {/each}
      <span class="text-[11px] font-mono text-slate-400 ml-2">{filteredRecords.length} records</span>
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

  <!-- Split View: Plot + List & JSON Detail -->
  <div class="flex-1 grid grid-cols-1 lg:grid-cols-12 gap-3 min-h-0 overflow-hidden">
    <!-- Left: Observer-centered ECharts plot -->
    <div class="lg:col-span-5 bg-slate-900/70 border border-slate-800 rounded-xl p-2 flex flex-col min-h-[240px]">
      <div class="flex items-center gap-1.5 text-[11px] font-semibold text-slate-300 px-1 pb-1">
        <MapPin class="w-3.5 h-3.5 text-cyan-400" />
        {i18n.t('scanner.geoPlotTitle')} ({geoRecords.length})
      </div>
      <div bind:this={chartEl} class="flex-1 w-full min-h-[200px]"></div>
    </div>

    <!-- Right: Records list & JSON detail -->
    <div class="lg:col-span-7 flex flex-col gap-2 min-h-0 overflow-hidden">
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
              <tr
                onclick={() => selectedRec = r}
                class="cursor-pointer transition-colors {selectedRec?.id === r.id ? 'bg-cyan-950/40' : 'hover:bg-slate-800/40'}"
              >
                <td class="px-2.5 py-1.5 font-mono text-[11px] text-slate-400 whitespace-nowrap">{formatTime(r.timestamp)}</td>
                <td class="px-2.5 py-1.5">
                  <span class="px-1.5 py-0.5 rounded text-[10px] font-bold {r.decoder_id === 'adsb' ? 'bg-sky-500/20 text-sky-300' : 'bg-emerald-500/20 text-emerald-300'}">
                    {r.decoder_id === 'adsb' ? 'ADS-B' : 'APRS'}
                  </span>
                </td>
                <td class="px-2.5 py-1.5 font-mono text-slate-200">{r.entity_id || '-'}</td>
                <td class="px-2.5 py-1.5 text-slate-300 truncate max-w-xs">{r.summary}</td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>

      {#if selectedRec}
        <div class="h-36 bg-slate-950 border border-slate-800 rounded-xl p-2.5 overflow-auto shrink-0">
          <div class="text-[10px] font-semibold text-slate-400 mb-1">JSON Payload — {selectedRec.entity_id}</div>
          <pre class="text-[10px] font-mono text-cyan-200 whitespace-pre-wrap">{JSON.stringify(selectedRec, null, 2)}</pre>
        </div>
      {/if}
    </div>
  </div>
</div>
