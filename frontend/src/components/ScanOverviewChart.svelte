<script>
  import { onMount, onDestroy } from 'svelte'
  import * as echarts from 'echarts'
  import { i18n } from '../i18n.svelte.js'

  let {
    signals = [],
    activeSignalId = null,
    status = {},
    onSelectSignal = () => {}
  } = $props()

  let chartContainer = $state(null)
  let chartInstance = null
  let resizeObserver = null

  let chartMode = $state('freq') // 'freq' | 'props'
  let scaleType = $state('linear') // 'linear' | 'log'
  let zoomRange = $state(null) // null = full range, or [minMHz, maxMHz]

  const presets = $derived([
    { id: 'all', label: i18n.t('scanner.presetAll'), range: null },
    { id: 'fm_air', label: '76-137 MHz', range: [76, 137] },
    { id: 'vhf', label: '144-170 MHz', range: [144, 170] },
    { id: 'uhf', label: '300-470 MHz', range: [300, 470] },
    { id: 'ism920', label: '915-930 MHz', range: [915, 930] },
    { id: 'lband', label: '1000+ MHz', range: [1000, Math.max(1766, (status?.end_freq_hz || 1766000000) / 1e6)] }
  ])

  let activePreset = $state('all')

  function getStatusColor(sig) {
    if (!sig.ai_analyzed) return '#94a3b8' // slate-400 (unanalyzed)
    if (sig.ai_status === 'unknown') return '#f43f5e' // rose-500 (unknown)
    if (sig.ai_status === 'known') return '#10b981' // emerald-500 (known)
    if (sig.ai_status === 'noise') return '#475569' // slate-600 (noise)
    return '#94a3b8'
  }

  function getStatusLabel(sig) {
    if (!sig.ai_analyzed) return i18n.t('scanner.legendUnanalyzed')
    if (sig.ai_status === 'unknown') return i18n.t('scanner.legendUnknown')
    if (sig.ai_status === 'known') return i18n.t('scanner.legendKnown')
    if (sig.ai_status === 'noise') return i18n.t('scanner.legendNoise')
    return i18n.t('scanner.legendUnanalyzed')
  }

  function calcSymbolSize(hits) {
    const h = Math.max(1, hits || 1)
    return Math.min(16, Math.max(5, 4.5 + Math.log2(h) * 2.1))
  }

  function applyPreset(p) {
    activePreset = p.id
    zoomRange = p.range
    if (chartInstance && chartMode === 'freq') {
      if (p.range) {
        chartInstance.dispatchAction({
          type: 'dataZoom',
          startValue: p.range[0],
          endValue: p.range[1]
        })
      } else {
        chartInstance.dispatchAction({
          type: 'dataZoom',
          start: 0,
          end: 100
        })
      }
    }
  }

  function escapeHtml(str) {
    if (!str) return ''
    return String(str)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
  }

  function buildOption() {
    const startMHz = Math.max(1, (status?.start_freq_hz || 24000000) / 1e6)
    const endMHz = Math.max(startMHz + 10, (status?.end_freq_hz || 1766000000) / 1e6)

    const isScanning =
      status?.state === 'scanning' ||
      status?.state === 'capturing' ||
      status?.state === 'calibrating'
    const currentMHz = status?.current_freq_hz ? status.current_freq_hz / 1e6 : null

    const statusPriority = (sig) => {
      if (sig.id === activeSignalId) return 4
      if (sig.ai_analyzed && sig.ai_status === 'unknown') return 3
      if (sig.ai_analyzed && sig.ai_status === 'known') return 2
      if (!sig.ai_analyzed) return 1
      return 0 // noise
    }

    const sortedSignals = [...signals].sort((a, b) => statusPriority(a) - statusPriority(b))

    const seriesData = sortedSignals.map((sig) => {
      const freqMHz = sig.freq_hz / 1e6
      const color = getStatusColor(sig)
      const isActive = sig.id === activeSignalId
      const xVal = chartMode === 'freq' ? freqMHz : (sig.flatness ?? 0)
      const yVal = sig.max_snr ?? 0

      let opacity = 0.55
      if (isActive) opacity = 1.0
      else if (sig.ai_analyzed && sig.ai_status === 'unknown') opacity = 0.95
      else if (sig.ai_analyzed && sig.ai_status === 'known') opacity = 0.85
      else if (sig.ai_analyzed && sig.ai_status === 'noise') opacity = 0.35

      return {
        value: [xVal, yVal],
        sig,
        symbolSize: calcSymbolSize(sig.hit_count),
        itemStyle: {
          color,
          opacity,
          borderColor: isActive ? '#ffffff' : color,
          borderWidth: isActive ? 2 : 0.8,
          shadowBlur: isActive ? 12 : sig.ai_status === 'unknown' ? 6 : 0,
          shadowColor: isActive ? '#ffffff' : color
        },
        label: {
          show: Boolean(isActive || (sig.ai_analyzed && sig.ai_status === 'unknown' && sig.ai_label)),
          position: 'top',
          formatter: () => {
            if (sig.ai_label) return sig.ai_label
            return `${freqMHz.toFixed(3)}`
          },
          color: isActive ? '#ffffff' : '#fda4af',
          fontSize: 10,
          fontWeight: isActive ? 'bold' : 'normal',
          backgroundColor: 'rgba(15, 23, 42, 0.75)',
          padding: [2, 4],
          borderRadius: 3
        }
      }
    })

    const activeData = seriesData.filter((d) => d.sig.id === activeSignalId)

    const markLines = []
    if (chartMode === 'freq' && isScanning && currentMHz && currentMHz >= startMHz && currentMHz <= endMHz) {
      markLines.push({
        xAxis: currentMHz,
        lineStyle: { color: '#34d399', type: 'dashed', width: 1.5 },
        label: {
          formatter: `${i18n.t('scanner.liveSweep')}: ${currentMHz.toFixed(1)} MHz`,
          color: '#34d399',
          fontSize: 10,
          position: 'insideEndTop'
        }
      })
    }

    const xAxisConfig =
      chartMode === 'freq'
        ? {
            type: scaleType === 'log' ? 'log' : 'value',
            name: 'MHz',
            nameTextStyle: { color: '#64748b', fontSize: 10 },
            min: zoomRange ? zoomRange[0] : startMHz,
            max: zoomRange ? zoomRange[1] : endMHz,
            axisLine: { lineStyle: { color: '#334155' } },
            axisLabel: {
              color: '#94a3b8',
              fontSize: 10,
              formatter: (v) => (v >= 1000 ? `${(v / 1000).toFixed(2)}G` : `${Math.round(v)}`)
            },
            splitLine: { lineStyle: { color: '#1e293b', type: 'dashed' } }
          }
        : {
            type: 'value',
            name: 'Flatness (0=Carrier, 1=Noise)',
            nameLocation: 'middle',
            nameGap: 22,
            nameTextStyle: { color: '#64748b', fontSize: 10 },
            min: 0,
            max: 1,
            axisLine: { lineStyle: { color: '#334155' } },
            axisLabel: { color: '#94a3b8', fontSize: 10 },
            splitLine: { lineStyle: { color: '#1e293b', type: 'dashed' } }
          }

    return {
      backgroundColor: 'transparent',
      animationDuration: 250,
      grid: {
        top: 24,
        left: 46,
        right: 20,
        bottom: chartMode === 'freq' ? 46 : 36
      },
      tooltip: {
        trigger: 'item',
        backgroundColor: 'rgba(15, 23, 42, 0.96)',
        borderColor: '#334155',
        borderWidth: 1,
        textStyle: { color: '#f8fafc', fontSize: 11 },
        formatter: (params) => {
          const sig = params?.data?.sig
          if (!sig) return ''
          const freq = (sig.freq_hz / 1e6).toFixed(4)
          const alloc =
            i18n.currentLocale === 'en'
              ? sig.band_allocation_en || sig.band_allocation || '-'
              : sig.band_allocation || sig.band_allocation_en || '-'
          const aiBadgeColor = getStatusColor(sig)
          const aiText = sig.ai_analyzed
            ? `${getStatusLabel(sig)}${sig.ai_label ? ` · ${escapeHtml(sig.ai_label)}` : ''}${sig.ai_confidence ? ` (${sig.ai_confidence})` : ''}`
            : getStatusLabel(sig)

          return `
            <div style="min-width: 200px;">
              <div style="font-family: monospace; font-weight: 700; font-size: 13px; color: #67e8f9; margin-bottom: 2px;">
                ${freq} MHz
              </div>
              <div style="color: #94a3b8; font-size: 11px; margin-bottom: 6px; max-width: 260px; white-space: normal;">
                ${escapeHtml(alloc)}
              </div>
              <div style="display: grid; grid-template-columns: auto auto; gap: 2px 12px; font-size: 11px;">
                <span style="color: #94a3b8;">Max / Avg SNR:</span>
                <span style="font-family: monospace; color: #34d399; text-align: right;">+${(sig.max_snr || 0).toFixed(1)} / +${(sig.avg_snr || 0).toFixed(1)} dB</span>
                <span style="color: #94a3b8;">Hits:</span>
                <span style="font-family: monospace; color: #e2e8f0; text-align: right;">${sig.hit_count || 0}</span>
                <span style="color: #94a3b8;">BW / Flatness:</span>
                <span style="font-family: monospace; color: #e2e8f0; text-align: right;">${((sig.bandwidth_hz || 0) / 1000).toFixed(1)} kHz / ${(sig.flatness ?? 0).toFixed(2)}</span>
              </div>
              <div style="margin-top: 6px; padding-top: 5px; border-top: 1px solid #1e293b; display: flex; align-items: center; gap: 6px;">
                <span style="display:inline-block;width:8px;height:8px;border-radius:9999px;background:${aiBadgeColor};"></span>
                <span style="color: #e2e8f0; font-weight: 600;">${aiText}</span>
              </div>
            </div>
          `
        }
      },
      dataZoom:
        chartMode === 'freq'
          ? [
              {
                type: 'inside',
                xAxisIndex: 0,
                filterMode: 'none'
              },
              {
                type: 'slider',
                xAxisIndex: 0,
                height: 14,
                bottom: 4,
                borderColor: '#1e293b',
                backgroundColor: 'rgba(15, 23, 42, 0.6)',
                fillerColor: 'rgba(6, 182, 212, 0.2)',
                handleStyle: { color: '#06b6d4' },
                textStyle: { color: '#64748b', fontSize: 9 },
                filterMode: 'none'
              }
            ]
          : [],
      xAxis: xAxisConfig,
      yAxis: {
        type: 'value',
        name: 'SNR (dB)',
        nameTextStyle: { color: '#64748b', fontSize: 10 },
        axisLine: { show: false },
        axisLabel: { color: '#94a3b8', fontSize: 10 },
        splitLine: { lineStyle: { color: '#1e293b', type: 'dashed' } }
      },
      labelLayout: {
        hideOverlap: true
      },
      series: [
        {
          name: 'Signals',
          type: 'scatter',
          data: seriesData,
          markLine:
            markLines.length > 0
              ? {
                  symbol: ['none', 'none'],
                  silent: true,
                  data: markLines
                }
              : undefined
        },
        ...(activeData.length > 0
          ? [
              {
                name: 'Selected',
                type: 'effectScatter',
                data: activeData,
                rippleEffect: { brushType: 'stroke', scale: 2.6 },
                silent: true,
                z: 10
              }
            ]
          : [])
      ]
    }
  }

  function initChart() {
    if (!chartContainer) return
    if (chartInstance) chartInstance.dispose()
    chartInstance = echarts.init(chartContainer, 'dark', { renderer: 'canvas' })
    chartInstance.on('click', (params) => {
      if (params?.data?.sig) {
        onSelectSignal(params.data.sig)
      }
    })
    chartInstance.setOption(buildOption(), true)
  }

  onMount(() => {
    initChart()
    if (typeof ResizeObserver !== 'undefined' && chartContainer) {
      resizeObserver = new ResizeObserver(() => {
        chartInstance?.resize()
      })
      resizeObserver.observe(chartContainer)
    }
  })

  onDestroy(() => {
    resizeObserver?.disconnect()
    if (chartInstance) {
      chartInstance.dispose()
      chartInstance = null
    }
  })

  $effect(() => {
    // Track reactive dependencies
    signals
    activeSignalId
    status?.current_freq_hz
    status?.state
    status?.start_freq_hz
    status?.end_freq_hz
    chartMode
    scaleType
    zoomRange
    i18n.currentLocale

    if (chartInstance) {
      chartInstance.setOption(buildOption(), true)
    }
  })
</script>

<div class="bg-slate-900/90 border border-slate-800 rounded-2xl p-3 flex flex-col gap-2 shrink-0">
  <!-- Header Controls -->
  <div class="flex flex-wrap items-center justify-between gap-2">
    <div class="flex items-center gap-3 flex-wrap">
      <span class="text-xs font-semibold text-slate-200">{i18n.t('scanner.overviewTitle')}</span>

      <!-- Mode Toggle -->
      <div class="flex items-center bg-slate-950 border border-slate-800 rounded-lg p-0.5 text-[11px]">
        <button
          onclick={() => { chartMode = 'freq' }}
          class="px-2 py-0.5 rounded-md cursor-pointer transition-colors {chartMode === 'freq' ? 'bg-cyan-600/30 text-cyan-300 font-semibold' : 'text-slate-400 hover:text-slate-200'}"
        >
          {i18n.t('scanner.overviewModeFreq')}
        </button>
        <button
          onclick={() => { chartMode = 'props' }}
          class="px-2 py-0.5 rounded-md cursor-pointer transition-colors {chartMode === 'props' ? 'bg-cyan-600/30 text-cyan-300 font-semibold' : 'text-slate-400 hover:text-slate-200'}"
        >
          {i18n.t('scanner.overviewModeProps')}
        </button>
      </div>

      {#if chartMode === 'freq'}
        <!-- Linear / Log Toggle -->
        <div class="flex items-center bg-slate-950 border border-slate-800 rounded-lg p-0.5 text-[11px]">
          <button
            onclick={() => { scaleType = 'linear' }}
            class="px-2 py-0.5 rounded-md cursor-pointer transition-colors {scaleType === 'linear' ? 'bg-slate-800 text-slate-200 font-semibold' : 'text-slate-500 hover:text-slate-300'}"
          >
            {i18n.t('scanner.scaleLinear')}
          </button>
          <button
            onclick={() => { scaleType = 'log' }}
            class="px-2 py-0.5 rounded-md cursor-pointer transition-colors {scaleType === 'log' ? 'bg-slate-800 text-slate-200 font-semibold' : 'text-slate-500 hover:text-slate-300'}"
          >
            {i18n.t('scanner.scaleLog')}
          </button>
        </div>

        <!-- Band Zoom Presets -->
        <div class="hidden md:flex items-center gap-1 text-[10px]">
          {#each presets as p}
            <button
              onclick={() => applyPreset(p)}
              class="px-2 py-0.5 rounded-md border cursor-pointer transition-colors {activePreset === p.id ? 'bg-cyan-950/60 border-cyan-500/40 text-cyan-300' : 'bg-slate-950/60 border-slate-800 text-slate-400 hover:text-slate-200'}"
            >
              {p.label}
            </button>
          {/each}
        </div>
      {/if}
    </div>

    <!-- Legend -->
    <div class="flex items-center gap-3 text-[10px] text-slate-400 flex-wrap">
      <span class="flex items-center gap-1"><span class="w-2 h-2 rounded-full bg-rose-500"></span>{i18n.t('scanner.legendUnknown')}</span>
      <span class="flex items-center gap-1"><span class="w-2 h-2 rounded-full bg-emerald-500"></span>{i18n.t('scanner.legendKnown')}</span>
      <span class="flex items-center gap-1"><span class="w-2 h-2 rounded-full bg-slate-400"></span>{i18n.t('scanner.legendUnanalyzed')}</span>
      <span class="flex items-center gap-1"><span class="w-2 h-2 rounded-full bg-slate-600"></span>{i18n.t('scanner.legendNoise')}</span>
      <span class="text-slate-500 hidden sm:inline">· {i18n.t('scanner.sizeByHits')}</span>
    </div>
  </div>

  <!-- Chart Canvas -->
  <div bind:this={chartContainer} class="w-full h-48"></div>
</div>
