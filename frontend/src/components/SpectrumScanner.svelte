<script>
  import { onMount, onDestroy } from 'svelte'
  import { marked } from 'marked'
  import DOMPurify from 'dompurify'
  import {
    Radar, Play, Square, ShieldAlert, Bot, Trash2, Search,
    Radio, RefreshCw, Sparkles, CheckSquare, Square as SquareIcon,
    HelpCircle, CheckCircle2, VolumeX, Clock, Activity, BarChart3,
    ArrowUp, ArrowDown, ArrowUpDown
  } from '@lucide/svelte'
  import { i18n } from '../i18n.svelte.js'
  import ScanOverviewChart from './ScanOverviewChart.svelte'
  import WeeklyHourlyHeatmap from './WeeklyHourlyHeatmap.svelte'
  import DecodableSignalsPanel from './DecodableSignalsPanel.svelte'
  import DecodedDataViewer from './DecodedDataViewer.svelte'

  let { onOpenInSDR = () => {} } = $props()

  let subTab = $state('signals') // signals | decodable | decoded
  let decoderStatus = $state({ state: 'idle' })

  let signals = $state([])
  let status = $state({
    state: 'idle',
    current_freq_hz: 0,
    start_freq_hz: 24000000,
    end_freq_hz: 1766000000,
    progress_pct: 0,
    signals_found: 0,
    last_message: '',
    preempt_reason: '',
    baseline_count: 0
  })

  let selectedIds = $state(new Set())
  let activeSignal = $state(null)
  let spectrogramSrc = $state('')
  let isLoadingSpec = $state(false)

  let searchQuery = $state('')
  let filterMode = $state('all') // all | unanalyzed | unknown | known | noise | has_spec | selected
  let categoryFilter = $state('all')
  let sortBy = $state('last_seen') // freq_hz | band_allocation | max_snr | bandwidth_hz | hit_count | ai_status | last_seen
  let sortDir = $state('desc') // asc | desc
  let showOverviewChart = $state(true)

  let aiProgress = $state({
    active: false,
    total: 0,
    current: 0,
    current_freq: 0,
    error: '',
    retrying: false,
    retry_attempt: 0,
    max_retries: 0,
    retry_wait_sec: 0,
    succeeded: 0,
    failed: 0
  })
  let actionMsg = $state('')
  let actionTone = $state('info') // info | warn | error
  let actionMsgTimer = null

  function setActionMsg(msg, tone = 'info', autoClearMs = 8000) {
    if (actionMsgTimer) {
      clearTimeout(actionMsgTimer)
      actionMsgTimer = null
    }
    actionMsg = msg || ''
    actionTone = tone
    if (actionMsg && autoClearMs > 0) {
      actionMsgTimer = setTimeout(() => {
        actionMsg = ''
        actionMsgTimer = null
      }, autoClearMs)
    }
  }

  const categorySummary = $derived.by(() => {
    const map = new Map()
    for (const s of signals) {
      const cat = s.band_category || 'other'
      const cur = map.get(cat) || { category: cat, total: 0, unknown: 0 }
      cur.total++
      if (s.ai_status === 'unknown') cur.unknown++
      map.set(cat, cur)
    }
    return Array.from(map.values()).sort((a, b) => b.total - a.total)
  })

  const filteredSignals = $derived.by(() => {
    const q = searchQuery.trim().toLowerCase()
    let list = signals.filter((s) => {
      if (filterMode === 'unanalyzed' && s.ai_analyzed) return false
      if (filterMode === 'unknown' && s.ai_status !== 'unknown') return false
      if (filterMode === 'known' && s.ai_status !== 'known') return false
      if (filterMode === 'noise' && s.ai_status !== 'noise') return false
      if (filterMode === 'has_spec' && !s.spectrogram_path) return false
      if (filterMode === 'selected' && !selectedIds.has(s.id)) return false
      if (categoryFilter !== 'all' && (s.band_category || 'other') !== categoryFilter) return false

      if (q) {
        const freqMHz = (s.freq_hz / 1e6).toFixed(4)
        const alloc = (s.band_allocation || '').toLowerCase()
        const allocEn = (s.band_allocation_en || '').toLowerCase()
        const label = (s.ai_label || '').toLowerCase()
        if (!freqMHz.includes(q) && !alloc.includes(q) && !allocEn.includes(q) && !label.includes(q)) {
          return false
        }
      }
      return true
    })

    const aiOrder = (s) => {
      if (!s.ai_analyzed) return 1
      if (s.ai_status === 'unknown') return 0
      if (s.ai_status === 'known') return 2
      if (s.ai_status === 'noise') return 3
      return 4
    }

    const dir = sortDir === 'asc' ? 1 : -1
    list = [...list].sort((a, b) => {
      let cmp = 0
      if (sortBy === 'freq_hz') {
        cmp = (a.freq_hz || 0) - (b.freq_hz || 0)
      } else if (sortBy === 'band_allocation') {
        cmp = getAlloc(a).localeCompare(getAlloc(b), i18n.currentLocale === 'ja' ? 'ja' : 'en')
      } else if (sortBy === 'max_snr') {
        cmp = (a.max_snr || 0) - (b.max_snr || 0)
      } else if (sortBy === 'bandwidth_hz') {
        cmp = (a.bandwidth_hz || 0) - (b.bandwidth_hz || 0)
      } else if (sortBy === 'hit_count') {
        cmp = (a.hit_count || 0) - (b.hit_count || 0)
      } else if (sortBy === 'ai_status') {
        cmp = aiOrder(a) - aiOrder(b)
      } else {
        cmp = new Date(a.last_seen).getTime() - new Date(b.last_seen).getTime()
      }
      if (cmp !== 0) return cmp * dir
      return (a.freq_hz || 0) - (b.freq_hz || 0)
    })
    return list
  })

  const hiddenSelectedCount = $derived.by(() => {
    if (selectedIds.size === 0) return 0
    const visibleIds = new Set(filteredSignals.map((s) => s.id))
    let count = 0
    for (const id of selectedIds) {
      if (!visibleIds.has(id)) count++
    }
    return count
  })

  const allVisibleSelected = $derived(
    filteredSignals.length > 0 && filteredSignals.every((s) => selectedIds.has(s.id))
  )

  const unknownCount = $derived(signals.filter((s) => s.ai_status === 'unknown').length)
  const unanalyzedCount = $derived(signals.filter((s) => !s.ai_analyzed).length)

  async function loadAll() {
    if (!window.go?.main?.App) return
    try {
      const [sigs, st, dst] = await Promise.all([
        window.go.main.App.GetScanSignals(),
        window.go.main.App.GetScannerStatus(),
        window.go.main.App.GetDecoderStatus?.()
      ])
      if (Array.isArray(sigs)) signals = sigs
      if (st) status = st
      if (dst) decoderStatus = dst
    } catch (err) {
      console.error('Failed to load scanner data:', err)
    }
  }

  onMount(async () => {
    await loadAll()
    if (window.runtime?.EventsOn) {
      window.runtime.EventsOn('scan_status', (st) => {
        if (st) status = st
      })
      window.runtime.EventsOn('decoder_status', (st) => {
        if (st) decoderStatus = st
      })
      window.runtime.EventsOn('auto_record_ended', () => {
        if (actionTone === 'warn') {
          setActionMsg('')
        }
      })
      window.runtime.EventsOn('scan_signal', (sig) => {
        if (!sig) return
        const idx = signals.findIndex((x) => x.id === sig.id)
        if (idx >= 0) {
          signals[idx] = sig
          signals = [...signals]
        } else {
          signals = [sig, ...signals]
        }
        if (activeSignal && activeSignal.id === sig.id) {
          activeSignal = sig
          loadSpectrogram(sig)
        }
      })
      window.runtime.EventsOn('scan_ai_progress', (p) => {
        if (!p) return
        if (p.done) {
          const succeeded = p.succeeded || 0
          const failed = p.failed || 0
          aiProgress = {
            active: false,
            total: p.total || 0,
            current: p.total || 0,
            current_freq: 0,
            error: failed > 0 ? (p.last_error || '') : '',
            retrying: false,
            retry_attempt: 0,
            max_retries: 0,
            retry_wait_sec: 0,
            succeeded,
            failed
          }
          if (failed > 0) {
            actionMsg = i18n.currentLocale === 'ja'
              ? `バッチAI解析完了: ${succeeded}件成功 / ${failed}件失敗 (${p.last_error || ''})`
              : `Batch AI analysis completed: ${succeeded} succeeded, ${failed} failed (${p.last_error || ''})`
          } else {
            actionMsg = i18n.currentLocale === 'ja'
              ? `バッチAI解析が完了しました (${succeeded || p.total || 0}件)`
              : `Batch AI analysis completed (${succeeded || p.total || 0})`
          }
        } else {
          aiProgress = {
            active: true,
            total: p.total || 0,
            current: p.current || 0,
            current_freq: p.current_freq || 0,
            error: p.error || '',
            retrying: Boolean(p.retrying),
            retry_attempt: p.retry_attempt || 0,
            max_retries: p.max_retries || 0,
            retry_wait_sec: p.retry_wait_sec || 0,
            succeeded: p.succeeded || 0,
            failed: p.failed || 0
          }
        }
      })
    }
  })

  onDestroy(() => {
    if (actionMsgTimer) {
      clearTimeout(actionMsgTimer)
      actionMsgTimer = null
    }
    if (window.runtime?.EventsOff) {
      window.runtime.EventsOff('scan_status')
      window.runtime.EventsOff('decoder_status')
      window.runtime.EventsOff('auto_record_ended')
      window.runtime.EventsOff('scan_signal')
      window.runtime.EventsOff('scan_ai_progress')
    }
  })

  async function loadSpectrogram(sig) {
    spectrogramSrc = ''
    if (!sig?.spectrogram_path || !window.go?.main?.App?.GetImageBase64) return
    isLoadingSpec = true
    try {
      const dataUrl = await window.go.main.App.GetImageBase64(sig.spectrogram_path)
      if (dataUrl) spectrogramSrc = dataUrl
    } catch (err) {
      console.error('Failed to load spectrogram:', err)
    } finally {
      isLoadingSpec = false
    }
  }

  function selectSignal(sig) {
    activeSignal = sig
    loadSpectrogram(sig)
  }

  function toggleSelect(id, e) {
    e?.stopPropagation()
    const next = new Set(selectedIds)
    if (next.has(id)) next.delete(id)
    else next.add(id)
    selectedIds = next
  }

  function toggleSelectAll() {
    if (allVisibleSelected) {
      const next = new Set(selectedIds)
      for (const s of filteredSignals) next.delete(s.id)
      selectedIds = next
    } else {
      const next = new Set(selectedIds)
      for (const s of filteredSignals) next.add(s.id)
      selectedIds = next
    }
  }

  function toggleSort(col) {
    if (sortBy === col) {
      sortDir = sortDir === 'asc' ? 'desc' : 'asc'
    } else {
      sortBy = col
      sortDir = (col === 'freq_hz' || col === 'band_allocation' || col === 'ai_status') ? 'asc' : 'desc'
    }
  }

  function showSelectedOnly() {
    searchQuery = ''
    categoryFilter = 'all'
    filterMode = 'selected'
  }

  function clearSelection() {
    selectedIds = new Set()
    if (filterMode === 'selected') {
      filterMode = 'all'
    }
  }

  async function startScan(baseline = false) {
    if (!window.go?.main?.App?.StartManualScan) return
    actionMsg = await window.go.main.App.StartManualScan(baseline)
  }

  async function stopScan() {
    if (!window.go?.main?.App?.StopManualScan) return
    actionMsg = await window.go.main.App.StopManualScan()
  }

  async function runBatchAI(ids) {
    if (!ids || ids.length === 0 || !window.go?.main?.App?.BatchAnalyzeScanSignals) return
    aiProgress = {
      active: true,
      total: ids.length,
      current: 0,
      current_freq: 0,
      error: '',
      retrying: false,
      retry_attempt: 0,
      max_retries: 0,
      retry_wait_sec: 0,
      succeeded: 0,
      failed: 0
    }
    actionMsg = await window.go.main.App.BatchAnalyzeScanSignals(ids, i18n.currentLocale)
  }

  async function deleteSelected() {
    const ids = Array.from(selectedIds)
    if (ids.length === 0 || !window.go?.main?.App?.DeleteScanSignals) return
    actionMsg = await window.go.main.App.DeleteScanSignals(ids)
    selectedIds = new Set()
    if (activeSignal && ids.includes(activeSignal.id)) {
      activeSignal = null
      spectrogramSrc = ''
    }
    await loadAll()
  }

  async function clearAll() {
    if (!window.go?.main?.App?.ClearScanSignals) return
    actionMsg = await window.go.main.App.ClearScanSignals()
    selectedIds = new Set()
    activeSignal = null
    spectrogramSrc = ''
    signals = []
  }

  async function requestReobserve(sig) {
    if (!sig || !window.go?.main?.App?.RequestSignalReobserve) return
    actionMsg = await window.go.main.App.RequestSignalReobserve(sig.id)
  }

  async function setManualStatus(sig, newStatus) {
    if (!sig || !window.go?.main?.App?.SetScanSignalStatus) return
    actionMsg = await window.go.main.App.SetScanSignalStatus(sig.id, newStatus)
  }

  async function reclassifyLogic() {
    if (!window.go?.main?.App?.ReclassifyAllScanSignalsWithLogic) return
    const res = await window.go.main.App.ReclassifyAllScanSignalsWithLogic(i18n.currentLocale)
    if (res?.ok) {
      actionMsg = `Logic: known=${res.known}, candidate=${res.candidate}, noise=${res.noise}, unknown(LLM)=${res.unknown}`
      await loadAll()
    } else {
      actionMsg = res?.error || 'Re-classification failed'
    }
  }

  async function analyzeUnknownOnly() {
    const ids = signals.filter((s) => s.needs_llm || s.ai_status === 'unknown').map((s) => s.id)
    if (ids.length === 0) {
      actionMsg = 'No unknown signals requiring LLM'
      return
    }
    await runBatchAI(ids)
  }

  function getAlloc(sig) {
    if (!sig) return '-'
    if (i18n.currentLocale === 'en') {
      return sig.band_allocation_en || sig.band_allocation || '-'
    }
    return sig.band_allocation || sig.band_allocation_en || '-'
  }

  function getCategoryLabel(cat) {
    const key = `scanner.categories.${cat}`
    const translated = i18n.t(key)
    return translated === key ? cat : translated
  }

  function renderMD(md) {
    if (!md) return ''
    return DOMPurify.sanitize(marked.parse(md))
  }

  function formatTime(ts) {
    if (!ts) return '-'
    const d = new Date(ts)
    if (isNaN(d.getTime())) return '-'
    return d.toLocaleString(i18n.currentLocale === 'ja' ? 'ja-JP' : 'en-US', {
      month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit'
    })
  }

  function formatPreemptReason(reason) {
    if (!reason) return ''
    if (i18n.currentLocale === 'ja') {
      if (reason === 'Upcoming satellite pass') return 'まもなく衛星パス開始'
      if (reason === 'Satellite recording started') return '衛星録画を実行中'
    }
    return reason
  }

  function formatDecoderMessage(st) {
    const msg = st?.last_message || ''
    if (st?.state === 'preempted' && i18n.currentLocale === 'ja') {
      const m = msg.match(/^Paused for (.+?) \(auto-resume queued\)$/)
      if (m) return `${m[1]} のため一時停止中（終了後に自動再開）`
    }
    return msg
  }

  const isRunning = $derived(
    status.state === 'scanning' || status.state === 'capturing' || status.state === 'calibrating'
  )
</script>

<div class="h-full flex flex-col bg-slate-950 text-slate-100 p-4 gap-3 overflow-hidden">
  <!-- Top Control & Status Bar -->
  <div class="bg-slate-900/90 border border-slate-800 rounded-2xl p-4 flex flex-wrap items-center justify-between gap-4 shrink-0">
    <div class="flex items-center gap-3 min-w-0">
      <div class="p-2.5 rounded-xl border {isRunning ? 'bg-emerald-500/15 border-emerald-500/40 text-emerald-400' : 'bg-cyan-500/10 border-cyan-500/30 text-cyan-400'}">
        <Radar class="w-5 h-5 {isRunning ? 'animate-spin' : ''}" />
      </div>
      <div class="min-w-0">
        <div class="flex items-center gap-2 flex-wrap">
          <h2 class="text-sm font-bold text-slate-100">{i18n.t('scanner.title')}</h2>
          <span class="px-2 py-0.5 rounded-full text-[10px] font-bold tracking-wider border
            {status.state === 'scanning' ? 'bg-emerald-500/20 text-emerald-300 border-emerald-500/40 uppercase' :
             status.state === 'capturing' ? 'bg-amber-500/20 text-amber-300 border-amber-500/40 uppercase' :
             status.state === 'calibrating' ? 'bg-purple-500/20 text-purple-300 border-purple-500/40 uppercase' :
             status.state === 'preempted' ? 'bg-amber-500/15 text-amber-300 border-amber-500/35' :
             'bg-slate-800 text-slate-400 border-slate-700 uppercase'}">
            {status.state === 'preempted' ? i18n.t('scanner.statePreempted') : status.state}
          </span>
          <span class="text-[11px] font-mono text-slate-400">
            {i18n.t('scanner.baselineCount', { count: status.baseline_count || 0 })}
          </span>
        </div>
        <div class="text-xs text-slate-400 mt-0.5 truncate">
          {#if status.last_message}
            {status.last_message}
          {:else}
            {i18n.t('scanner.subtitle')}
          {/if}
          {#if status.state === 'preempted' && status.preempt_reason}
            <span class="text-amber-300/90 ml-2">({formatPreemptReason(status.preempt_reason)})</span>
          {/if}
        </div>
        {#if isRunning}
          <div class="w-64 h-1.5 bg-slate-800 rounded-full overflow-hidden mt-1.5">
            <div class="h-full bg-cyan-500 transition-all duration-300" style="width: {status.progress_pct || 0}%"></div>
          </div>
        {/if}
      </div>
    </div>

    <div class="flex items-center gap-2 flex-wrap">
      {#if !isRunning}
        <button
          onclick={() => startScan(false)}
          class="px-3.5 py-2 bg-cyan-600 hover:bg-cyan-500 text-white rounded-xl text-xs font-semibold flex items-center gap-1.5 shadow-lg shadow-cyan-600/20 cursor-pointer transition-all"
        >
          <Play class="w-3.5 h-3.5" />
          {i18n.t('scanner.startScan')}
        </button>
        <button
          onclick={() => startScan(true)}
          class="px-3 py-2 bg-slate-800 hover:bg-slate-700 text-purple-300 border border-purple-500/30 rounded-xl text-xs font-semibold flex items-center gap-1.5 cursor-pointer transition-all"
          title={i18n.t('scanner.baselineHint')}
        >
          <ShieldAlert class="w-3.5 h-3.5" />
          {i18n.t('scanner.calibrateBaseline')}
        </button>
      {:else}
        <button
          onclick={stopScan}
          class="px-3.5 py-2 bg-rose-600 hover:bg-rose-500 text-white rounded-xl text-xs font-semibold flex items-center gap-1.5 cursor-pointer transition-all"
        >
          <Square class="w-3.5 h-3.5" />
          {i18n.t('scanner.stopScan')}
        </button>
      {/if}

      <button
        onclick={reclassifyLogic}
        class="px-3 py-2 bg-slate-800 hover:bg-slate-700 text-cyan-300 border border-cyan-500/30 rounded-xl text-xs font-semibold flex items-center gap-1.5 cursor-pointer transition-all"
      >
        <RefreshCw class="w-3.5 h-3.5" />
        {i18n.t('scanner.reclassifyLogic')}
      </button>

      <button
        onclick={analyzeUnknownOnly}
        disabled={aiProgress.active}
        class="px-3 py-2 bg-slate-800 hover:bg-slate-700 disabled:opacity-40 text-indigo-300 border border-indigo-500/30 rounded-xl text-xs font-semibold flex items-center gap-1.5 cursor-pointer transition-all"
      >
        <Sparkles class="w-3.5 h-3.5" />
        {i18n.t('scanner.analyzeUnknownOnly')}
      </button>

      <button
        onclick={() => runBatchAI(Array.from(selectedIds))}
        disabled={selectedIds.size === 0 || aiProgress.active}
        class="px-3.5 py-2 bg-indigo-600 hover:bg-indigo-500 disabled:opacity-40 disabled:cursor-not-allowed text-white rounded-xl text-xs font-semibold flex items-center gap-1.5 shadow-lg shadow-indigo-600/20 cursor-pointer transition-all"
      >
        <Bot class="w-3.5 h-3.5" />
        {i18n.t('scanner.batchAnalyze', { count: selectedIds.size })}
      </button>

      {#if selectedIds.size > 0}
        <button
          onclick={deleteSelected}
          class="px-3 py-2 bg-rose-950/60 hover:bg-rose-900/80 text-rose-300 border border-rose-500/30 rounded-xl text-xs font-semibold flex items-center gap-1.5 cursor-pointer transition-all"
        >
          <Trash2 class="w-3.5 h-3.5" />
          {selectedIds.size}
        </button>
      {/if}
    </div>
  </div>

  {#if aiProgress.active}
    <div class="bg-indigo-950/60 border border-indigo-500/40 rounded-xl px-4 py-2 flex items-center justify-between text-xs text-indigo-200 shrink-0">
      <div class="flex items-center gap-2">
        <Sparkles class="w-4 h-4 text-indigo-400 animate-pulse" />
        <span>
          {i18n.t('scanner.aiAnalyzingProgress', {
            current: aiProgress.current,
            total: aiProgress.total,
            freq: aiProgress.current_freq ? (aiProgress.current_freq / 1e6).toFixed(4) : '...'
          })}
        </span>
        {#if aiProgress.retrying}
          <span class="text-amber-300 ml-2">
            {i18n.currentLocale === 'ja'
              ? `レート制限/一時エラーのため ${aiProgress.retry_wait_sec}秒後にリトライ (${aiProgress.retry_attempt}/${aiProgress.max_retries})...`
              : `Rate limited, retrying in ${aiProgress.retry_wait_sec}s (${aiProgress.retry_attempt}/${aiProgress.max_retries})...`}
          </span>
        {:else if aiProgress.error}
          <span class="text-rose-300 ml-2">({aiProgress.error})</span>
        {/if}
      </div>
      <div class="w-40 h-1.5 bg-indigo-950 rounded-full overflow-hidden">
        <div class="h-full bg-indigo-400 transition-all" style="width: {aiProgress.total ? (aiProgress.current / aiProgress.total) * 100 : 0}%"></div>
      </div>
    </div>
  {:else if actionMsg}
    <div class="border rounded-xl px-4 py-1.5 flex items-center justify-between text-xs shrink-0
      {actionTone === 'warn' ? 'bg-amber-950/40 border-amber-500/40 text-amber-200' :
       actionTone === 'error' ? 'bg-rose-950/40 border-rose-500/40 text-rose-200' :
       'bg-slate-900/70 border-slate-800 text-slate-300'}">
      <span>{actionMsg}</span>
      <button onclick={() => setActionMsg('')} class="opacity-70 hover:opacity-100 cursor-pointer">×</button>
    </div>
  {/if}

  <!-- Active Decoder Status Banner (visible on ALL sub-tabs) -->
  {#if decoderStatus?.state === 'decoding' || decoderStatus?.state === 'probing' || decoderStatus?.state === 'preempted'}
    <div class="bg-slate-900/90 border {decoderStatus.state === 'preempted' ? 'border-amber-500/35' : 'border-emerald-500/40'} rounded-xl px-4 py-2 flex items-center justify-between gap-3 shrink-0">
      <div class="flex items-center gap-2.5 min-w-0">
        <Activity class="w-4 h-4 {decoderStatus.state === 'preempted' ? 'text-amber-400' : 'text-emerald-400 animate-pulse'} shrink-0" />
        <div class="text-xs min-w-0 truncate">
          <span class="px-1.5 py-0.5 rounded text-[10px] font-bold mr-1.5 {decoderStatus.state === 'preempted' ? 'bg-amber-500/15 text-amber-300' : 'bg-emerald-500/20 text-emerald-300 uppercase'}">
            {decoderStatus.state === 'preempted' ? i18n.t('scanner.statePreempted') : decoderStatus.state}
          </span>
          <span class="font-bold text-slate-100">{decoderStatus.decoder_name || decoderStatus.decoder_id}</span>
          {#if decoderStatus.freq_hz}
            <span class="font-mono text-cyan-300 ml-1.5">{(decoderStatus.freq_hz / 1e6).toFixed(3)} MHz</span>
          {/if}
          {#if decoderStatus.sample_rate_hz}
            <span class="text-[10px] font-mono text-slate-400 ml-1.5">({(decoderStatus.sample_rate_hz / 1e6).toFixed(2)} MSPS)</span>
          {/if}
          <span class="ml-2 text-slate-300">{formatDecoderMessage(decoderStatus)}</span>
        </div>
      </div>
      {#if decoderStatus.state === 'decoding' || decoderStatus.state === 'probing'}
        <button
          onclick={async () => { if (window.go?.main?.App?.StopDecoderCapture) actionMsg = await window.go.main.App.StopDecoderCapture() }}
          class="px-3 py-1 bg-rose-600 hover:bg-rose-500 text-white rounded-lg text-[11px] font-semibold flex items-center gap-1 shrink-0 cursor-pointer"
        >
          <Square class="w-3 h-3" />
          {i18n.t('scanner.stopScan')}
        </button>
      {/if}
    </div>
  {/if}

  <!-- Sub-Tab Switcher: All Signals | Decodable Signals | Decoded Data -->
  <div class="flex items-center gap-1.5 border-b border-slate-800 pb-2 shrink-0">
    <button
      onclick={() => subTab = 'signals'}
      class="px-3 py-1.5 rounded-lg text-xs font-semibold cursor-pointer transition-colors {subTab === 'signals' ? 'bg-cyan-600 text-white' : 'bg-slate-900 text-slate-400 hover:text-slate-200'}"
    >
      {i18n.t('scanner.tabSignals')} ({signals.length})
    </button>
    <button
      onclick={() => subTab = 'decodable'}
      class="px-3 py-1.5 rounded-lg text-xs font-semibold cursor-pointer transition-colors {subTab === 'decodable' ? 'bg-emerald-600 text-white' : 'bg-slate-900 text-slate-400 hover:text-slate-200'}"
    >
      {i18n.t('scanner.tabDecodable')}
    </button>
    <button
      onclick={() => subTab = 'decoded'}
      class="px-3 py-1.5 rounded-lg text-xs font-semibold cursor-pointer transition-colors {subTab === 'decoded' ? 'bg-indigo-600 text-white' : 'bg-slate-900 text-slate-400 hover:text-slate-200'}"
    >
      {i18n.t('scanner.tabDecoded')}
    </button>
  </div>

  {#if subTab === 'decodable'}
    <div class="flex-1 min-h-0 overflow-hidden">
      <DecodableSignalsPanel
        {signals}
        {decoderStatus}
        onAction={(msg, tone = 'info') => setActionMsg(msg, tone)}
        onOpenDataTab={() => subTab = 'decoded'}
      />
    </div>
  {:else if subTab === 'decoded'}
    <div class="flex-1 min-h-0 overflow-hidden">
      <DecodedDataViewer />
    </div>
  {:else}
  <!-- Filter & Summary Bar -->
  <div class="flex flex-wrap items-center justify-between gap-3 shrink-0">
    <div class="flex items-center gap-2 flex-wrap">
      <div class="relative">
        <Search class="w-3.5 h-3.5 text-slate-500 absolute left-3 top-1/2 -translate-y-1/2" />
        <input
          type="text"
          bind:value={searchQuery}
          placeholder={i18n.t('scanner.searchPlaceholder')}
          class="bg-slate-900 border border-slate-800 rounded-xl pl-8 pr-3 py-1.5 text-xs text-slate-200 focus:outline-none focus:border-cyan-500 w-56"
        />
      </div>

      <select
        bind:value={filterMode}
        class="bg-slate-900 border border-slate-800 rounded-xl px-3 py-1.5 text-xs text-slate-200 focus:outline-none focus:border-cyan-500 cursor-pointer"
      >
        <option value="all">{i18n.t('scanner.filterAll')} ({signals.length})</option>
        <option value="unknown">{i18n.t('scanner.filterUnknown')} ({unknownCount})</option>
        <option value="unanalyzed">{i18n.t('scanner.filterUnanalyzed')} ({unanalyzedCount})</option>
        <option value="known">{i18n.t('scanner.filterKnown')}</option>
        <option value="noise">{i18n.t('scanner.filterNoise')}</option>
        <option value="has_spec">{i18n.t('scanner.filterHasSpec')}</option>
        <option value="selected">{i18n.t('scanner.filterSelected')} ({selectedIds.size})</option>
      </select>
    </div>

    <div class="flex items-center gap-2">
      <button
        onclick={() => { showOverviewChart = !showOverviewChart }}
        class="px-2.5 py-1.5 text-[11px] rounded-lg border flex items-center gap-1.5 transition-colors cursor-pointer {showOverviewChart ? 'bg-cyan-950/50 border-cyan-500/40 text-cyan-300' : 'bg-slate-900 border-slate-800 text-slate-400 hover:text-slate-200'}"
      >
        <BarChart3 class="w-3.5 h-3.5" />
        {showOverviewChart ? i18n.t('scanner.hideChart') : i18n.t('scanner.showChart')}
      </button>

      {#if signals.length > 0}
        <button
          onclick={clearAll}
          class="px-2.5 py-1.5 text-[11px] text-slate-400 hover:text-rose-300 hover:bg-rose-950/40 rounded-lg transition-colors cursor-pointer"
        >
          {i18n.t('scanner.clearAll')}
        </button>
      {/if}
    </div>
  </div>

  {#if categorySummary.length > 1}
    <div class="flex items-center gap-1.5 flex-wrap shrink-0 text-[11px]">
      <span class="text-slate-500 mr-1">{i18n.t('scanner.bandSummary')}:</span>
      <button
        onclick={() => { categoryFilter = 'all' }}
        class="px-2 py-0.5 rounded-full border cursor-pointer transition-colors {categoryFilter === 'all' ? 'bg-cyan-600/25 border-cyan-500/40 text-cyan-300 font-semibold' : 'bg-slate-900 border-slate-800 text-slate-400 hover:text-slate-200'}"
      >
        {i18n.t('scanner.presetAll')} ({signals.length})
      </button>
      {#each categorySummary as cat}
        <button
          onclick={() => { categoryFilter = categoryFilter === cat.category ? 'all' : cat.category }}
          class="px-2 py-0.5 rounded-full border flex items-center gap-1 cursor-pointer transition-colors {categoryFilter === cat.category ? 'bg-cyan-600/25 border-cyan-500/40 text-cyan-300 font-semibold' : 'bg-slate-900 border-slate-800 text-slate-400 hover:text-slate-200'}"
        >
          <span>{getCategoryLabel(cat.category)}</span>
          <span class="font-mono text-[10px] text-slate-500">{cat.total}</span>
          {#if cat.unknown > 0}
            <span class="px-1 rounded-full bg-rose-500/20 text-rose-300 font-mono text-[9px]">{cat.unknown}?</span>
          {/if}
        </button>
      {/each}
    </div>
  {/if}

  {#if showOverviewChart && (signals.length > 0 || isRunning)}
    <ScanOverviewChart
      signals={filteredSignals}
      activeSignalId={activeSignal?.id || null}
      {status}
      onSelectSignal={selectSignal}
    />
  {/if}

  <!-- Main Split View: Signal List & Detail Inspector -->
  <div class="flex-1 min-h-0 grid grid-cols-1 lg:grid-cols-12 gap-4 overflow-hidden">
    <!-- Left: Signal Table -->
    <div class="{activeSignal ? 'lg:col-span-7' : 'lg:col-span-12'} bg-slate-900/90 border border-slate-800 rounded-2xl overflow-hidden flex flex-col">
      {#if hiddenSelectedCount > 0}
        <div class="bg-amber-950/50 border-b border-amber-500/30 px-3 py-1.5 flex items-center justify-between gap-2 text-xs text-amber-200 shrink-0">
          <span>{i18n.t('scanner.hiddenSelectedNotice', { count: hiddenSelectedCount })}</span>
          <div class="flex items-center gap-2 shrink-0">
            <button
              type="button"
              onclick={showSelectedOnly}
              class="px-2 py-0.5 rounded-md bg-amber-500/20 hover:bg-amber-500/30 border border-amber-500/40 text-amber-200 text-[11px] font-semibold cursor-pointer transition-colors"
            >
              {i18n.t('scanner.showSelectedOnly')}
            </button>
            <button
              type="button"
              onclick={clearSelection}
              class="px-2 py-0.5 rounded-md bg-slate-800/80 hover:bg-slate-700 border border-slate-700 text-slate-300 text-[11px] cursor-pointer transition-colors"
            >
              {i18n.t('scanner.clearSelection')}
            </button>
          </div>
        </div>
      {/if}
      <div class="overflow-auto flex-1">
        <table class="w-full text-left border-collapse">
          <thead class="bg-slate-950/90 sticky top-0 z-10 text-[11px] font-semibold text-slate-400 uppercase tracking-wider border-b border-slate-800">
            <tr>
              <th class="px-2.5 py-1.5 w-8">
                <button onclick={toggleSelectAll} class="text-slate-400 hover:text-cyan-400 cursor-pointer flex items-center">
                  {#if allVisibleSelected}
                    <CheckSquare class="w-3.5 h-3.5 text-cyan-400" />
                  {:else}
                    <SquareIcon class="w-3.5 h-3.5" />
                  {/if}
                </button>
              </th>
              <th class="px-2.5 py-1.5">
                <button
                  type="button"
                  onclick={() => toggleSort('freq_hz')}
                  class="group inline-flex items-center gap-1 cursor-pointer hover:text-slate-200 transition-colors {sortBy === 'freq_hz' ? 'text-cyan-300' : ''}"
                >
                  <span>{i18n.t('scanner.colFreq')}</span>
                  {#if sortBy === 'freq_hz'}
                    {#if sortDir === 'asc'}
                      <ArrowUp class="w-3 h-3 shrink-0" />
                    {:else}
                      <ArrowDown class="w-3 h-3 shrink-0" />
                    {/if}
                  {:else}
                    <ArrowUpDown class="w-3 h-3 shrink-0 opacity-0 group-hover:opacity-60 transition-opacity" />
                  {/if}
                </button>
              </th>
              <th class="px-2.5 py-1.5">
                <button
                  type="button"
                  onclick={() => toggleSort('band_allocation')}
                  class="group inline-flex items-center gap-1 cursor-pointer hover:text-slate-200 transition-colors {sortBy === 'band_allocation' ? 'text-cyan-300' : ''}"
                >
                  <span>{i18n.t('scanner.colAllocation')}</span>
                  {#if sortBy === 'band_allocation'}
                    {#if sortDir === 'asc'}
                      <ArrowUp class="w-3 h-3 shrink-0" />
                    {:else}
                      <ArrowDown class="w-3 h-3 shrink-0" />
                    {/if}
                  {:else}
                    <ArrowUpDown class="w-3 h-3 shrink-0 opacity-0 group-hover:opacity-60 transition-opacity" />
                  {/if}
                </button>
              </th>
              <th class="px-2.5 py-1.5 text-right">
                <button
                  type="button"
                  onclick={() => toggleSort('max_snr')}
                  class="group inline-flex items-center justify-end gap-1 w-full cursor-pointer hover:text-slate-200 transition-colors {sortBy === 'max_snr' ? 'text-cyan-300' : ''}"
                >
                  <span>{i18n.t('scanner.colSNR')}</span>
                  {#if sortBy === 'max_snr'}
                    {#if sortDir === 'asc'}
                      <ArrowUp class="w-3 h-3 shrink-0" />
                    {:else}
                      <ArrowDown class="w-3 h-3 shrink-0" />
                    {/if}
                  {:else}
                    <ArrowUpDown class="w-3 h-3 shrink-0 opacity-0 group-hover:opacity-60 transition-opacity" />
                  {/if}
                </button>
              </th>
              <th class="px-2.5 py-1.5 text-right">
                <button
                  type="button"
                  onclick={() => toggleSort('bandwidth_hz')}
                  class="group inline-flex items-center justify-end gap-1 w-full cursor-pointer hover:text-slate-200 transition-colors {sortBy === 'bandwidth_hz' ? 'text-cyan-300' : ''}"
                >
                  <span>{i18n.t('scanner.colBW')}</span>
                  {#if sortBy === 'bandwidth_hz'}
                    {#if sortDir === 'asc'}
                      <ArrowUp class="w-3 h-3 shrink-0" />
                    {:else}
                      <ArrowDown class="w-3 h-3 shrink-0" />
                    {/if}
                  {:else}
                    <ArrowUpDown class="w-3 h-3 shrink-0 opacity-0 group-hover:opacity-60 transition-opacity" />
                  {/if}
                </button>
              </th>
              <th class="px-2.5 py-1.5 text-right">
                <button
                  type="button"
                  onclick={() => toggleSort('hit_count')}
                  class="group inline-flex items-center justify-end gap-1 w-full cursor-pointer hover:text-slate-200 transition-colors {sortBy === 'hit_count' ? 'text-cyan-300' : ''}"
                >
                  <span>{i18n.t('scanner.colHits')}</span>
                  {#if sortBy === 'hit_count'}
                    {#if sortDir === 'asc'}
                      <ArrowUp class="w-3 h-3 shrink-0" />
                    {:else}
                      <ArrowDown class="w-3 h-3 shrink-0" />
                    {/if}
                  {:else}
                    <ArrowUpDown class="w-3 h-3 shrink-0 opacity-0 group-hover:opacity-60 transition-opacity" />
                  {/if}
                </button>
              </th>
              <th class="px-2.5 py-1.5">
                <button
                  type="button"
                  onclick={() => toggleSort('ai_status')}
                  class="group inline-flex items-center gap-1 cursor-pointer hover:text-slate-200 transition-colors {sortBy === 'ai_status' ? 'text-cyan-300' : ''}"
                >
                  <span>{i18n.t('scanner.colAI')}</span>
                  {#if sortBy === 'ai_status'}
                    {#if sortDir === 'asc'}
                      <ArrowUp class="w-3 h-3 shrink-0" />
                    {:else}
                      <ArrowDown class="w-3 h-3 shrink-0" />
                    {/if}
                  {:else}
                    <ArrowUpDown class="w-3 h-3 shrink-0 opacity-0 group-hover:opacity-60 transition-opacity" />
                  {/if}
                </button>
              </th>
              <th class="px-2.5 py-1.5">
                <button
                  type="button"
                  onclick={() => toggleSort('last_seen')}
                  class="group inline-flex items-center gap-1 cursor-pointer hover:text-slate-200 transition-colors {sortBy === 'last_seen' ? 'text-cyan-300' : ''}"
                >
                  <span>{i18n.t('scanner.colLastSeen')}</span>
                  {#if sortBy === 'last_seen'}
                    {#if sortDir === 'asc'}
                      <ArrowUp class="w-3 h-3 shrink-0" />
                    {:else}
                      <ArrowDown class="w-3 h-3 shrink-0" />
                    {/if}
                  {:else}
                    <ArrowUpDown class="w-3 h-3 shrink-0 opacity-0 group-hover:opacity-60 transition-opacity" />
                  {/if}
                </button>
              </th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-800/70 text-xs">
            {#if filteredSignals.length === 0}
              <tr>
                <td colspan="8" class="p-8 text-center text-slate-500">
                  {i18n.t('scanner.emptyList')}
                </td>
              </tr>
            {:else}
              {#each filteredSignals as sig (sig.id)}
                <tr
                  onclick={() => selectSignal(sig)}
                  class="hover:bg-slate-800/60 cursor-pointer transition-colors {activeSignal?.id === sig.id ? 'bg-cyan-950/40' : ''}"
                >
                  <td class="px-2.5 py-1" onclick={(e) => toggleSelect(sig.id, e)}>
                    {#if selectedIds.has(sig.id)}
                      <CheckSquare class="w-3.5 h-3.5 text-cyan-400" />
                    {:else}
                      <SquareIcon class="w-3.5 h-3.5 text-slate-600 hover:text-slate-400" />
                    {/if}
                  </td>
                  <td class="px-2.5 py-1 font-mono font-bold text-cyan-300 whitespace-nowrap">
                    {(sig.freq_hz / 1e6).toFixed(4)} MHz
                    {#if sig.spectrogram_path}
                      <span class="ml-1 inline-block w-1.5 h-1.5 rounded-full bg-amber-400" title="Spectrogram saved"></span>
                    {/if}
                  </td>
                  <td class="px-2.5 py-1 text-slate-300 max-w-[180px] truncate" title={getAlloc(sig)}>
                    {getAlloc(sig)}
                  </td>
                  <td class="px-2.5 py-1 text-right font-mono font-semibold text-emerald-400">
                    +{sig.max_snr?.toFixed(1)} dB
                  </td>
                  <td class="px-2.5 py-1 text-right font-mono text-slate-400">
                    {(sig.bandwidth_hz / 1000).toFixed(1)} kHz
                  </td>
                  <td class="px-2.5 py-1 text-right font-mono text-slate-300">
                    {sig.hit_count}
                  </td>
                  <td class="px-2.5 py-1 whitespace-nowrap">
                    {#if sig.ai_analyzed}
                      {#if sig.ai_status === 'unknown'}
                        <span
                          class="inline-flex items-center gap-1 px-1.5 py-0 rounded-full text-[10px] font-bold bg-rose-500/20 text-rose-300 border border-rose-500/40 leading-4 whitespace-nowrap"
                          title={`${sig.classification_src === 'logic' ? '[Logic] ' : ''}${sig.ai_label || i18n.t('scanner.statusUnknownShort')}${sig.logic_confidence ? ` (${sig.logic_confidence}%)` : ''}`}
                        >
                          <HelpCircle class="w-2.5 h-2.5 shrink-0" />
                          {i18n.t('scanner.statusUnknownShort')}
                        </span>
                      {:else if sig.ai_status === 'noise'}
                        <span
                          class="inline-flex items-center gap-1 px-1.5 py-0 rounded-full text-[10px] font-bold bg-slate-800/80 text-slate-400 border border-slate-700/60 leading-4 whitespace-nowrap"
                          title={`${sig.classification_src === 'logic' ? '[Logic] ' : ''}${sig.ai_label || i18n.t('scanner.statusNoiseShort')}${sig.logic_confidence ? ` (${sig.logic_confidence}%)` : ''}`}
                        >
                          <VolumeX class="w-2.5 h-2.5 shrink-0" />
                          {i18n.t('scanner.statusNoiseShort')}
                          {#if sig.classification_src === 'logic'}<span class="opacity-60 font-mono">{sig.logic_confidence}%</span>{/if}
                        </span>
                      {:else}
                        <span
                          class="inline-flex items-center gap-1 px-1.5 py-0 rounded-full text-[10px] font-bold bg-emerald-500/20 text-emerald-300 border border-emerald-500/40 leading-4 whitespace-nowrap"
                          title={`${sig.classification_src === 'logic' ? '[Logic] ' : ''}${sig.ai_label || i18n.t('scanner.statusKnownShort')}${sig.logic_confidence ? ` (${sig.logic_confidence}%)` : ''}`}
                        >
                          <CheckCircle2 class="w-2.5 h-2.5 shrink-0" />
                          {i18n.t('scanner.statusKnownShort')}
                          {#if sig.classification_src === 'logic'}<span class="opacity-60 font-mono">{sig.logic_confidence}%</span>{/if}
                        </span>
                      {/if}
                    {:else if sig.logic_evaluated}
                      {#if sig.logic_status === 'unknown'}
                        <span
                          class="inline-flex items-center gap-1 px-1.5 py-0 rounded-full text-[10px] font-bold bg-rose-500/20 text-rose-300 border border-rose-500/40 leading-4 whitespace-nowrap"
                          title={`[Logic] ${sig.logic_label || ''} (${sig.logic_confidence || 0}%)`}
                        >
                          <HelpCircle class="w-2.5 h-2.5 shrink-0" />
                          {i18n.t('scanner.statusUnknownShort')}
                          <span class="opacity-70 font-mono">{sig.logic_confidence || 0}%</span>
                        </span>
                      {:else if sig.logic_status === 'candidate'}
                        <span
                          class="inline-flex items-center gap-1 px-1.5 py-0 rounded-full text-[10px] font-bold bg-amber-500/15 text-amber-300 border border-amber-500/30 leading-4 whitespace-nowrap"
                          title={`[Logic] ${sig.logic_label || ''} (${sig.logic_confidence || 0}%)`}
                        >
                          {i18n.t('scanner.candidate')}
                          <span class="opacity-70 font-mono">{sig.logic_confidence || 0}%</span>
                        </span>
                      {:else}
                        <span
                          class="inline-flex items-center gap-1 px-1.5 py-0 rounded-full text-[10px] font-bold bg-slate-800/80 text-slate-300 border border-slate-700/60 leading-4 whitespace-nowrap"
                          title={`[Logic] ${sig.logic_label || ''} (${sig.logic_confidence || 0}%)`}
                        >
                          {sig.logic_status} {sig.logic_confidence || 0}%
                        </span>
                      {/if}
                    {:else}
                      <span class="inline-flex items-center px-1.5 py-0 rounded-full text-[10px] bg-slate-800/40 text-slate-400 border border-slate-700/40 leading-4 whitespace-nowrap">
                        {i18n.t('scanner.unanalyzed')}
                      </span>
                    {/if}
                  </td>
                  <td class="px-2.5 py-1 text-slate-400 whitespace-nowrap font-mono text-[11px]">
                    {formatTime(sig.last_seen)}
                  </td>
                </tr>
              {/each}
            {/if}
          </tbody>
        </table>
      </div>
    </div>

    <!-- Right: Detail Inspector -->
    {#if activeSignal}
      <div class="lg:col-span-5 bg-slate-900/90 border border-slate-800 rounded-2xl p-4 overflow-y-auto space-y-4">
        <div class="flex items-start justify-between gap-2 border-b border-slate-800 pb-3">
          <div>
            <div class="text-lg font-mono font-bold text-cyan-300">
              {(activeSignal.freq_hz / 1e6).toFixed(4)} MHz
            </div>
            <div class="text-xs text-slate-400 mt-0.5">{getAlloc(activeSignal)}</div>
          </div>
          <button
            onclick={() => { activeSignal = null; spectrogramSrc = '' }}
            class="px-2 py-1 text-xs text-slate-400 hover:text-slate-200 hover:bg-slate-800 rounded-lg cursor-pointer"
          >
            ✕
          </button>
        </div>

        <!-- Quick Actions for Deep Investigation -->
        <div class="flex flex-wrap gap-2">
          <button
            onclick={() => onOpenInSDR(activeSignal.freq_hz)}
            class="px-3 py-1.5 bg-cyan-600/20 hover:bg-cyan-600/30 text-cyan-300 border border-cyan-500/30 rounded-xl text-xs font-semibold flex items-center gap-1.5 cursor-pointer"
          >
            <Radio class="w-3.5 h-3.5" />
            {i18n.t('scanner.openInSDR')}
          </button>
          <button
            onclick={() => requestReobserve(activeSignal)}
            class="px-3 py-1.5 bg-slate-800 hover:bg-slate-700 text-slate-200 border border-slate-700 rounded-xl text-xs font-semibold flex items-center gap-1.5 cursor-pointer"
          >
            <RefreshCw class="w-3.5 h-3.5 {activeSignal.pending_reobserve ? 'animate-spin text-amber-400' : ''}" />
            {activeSignal.pending_reobserve ? i18n.t('scanner.reobserveQueued') : i18n.t('scanner.reobserve')}
          </button>
          <button
            onclick={() => runBatchAI([activeSignal.id])}
            disabled={aiProgress.active}
            class="px-3 py-1.5 bg-indigo-600 hover:bg-indigo-500 disabled:opacity-40 text-white rounded-xl text-xs font-semibold flex items-center gap-1.5 cursor-pointer"
          >
            <Bot class="w-3.5 h-3.5" />
            {i18n.t('scanner.analyzeOne')}
          </button>
        </div>

        <!-- Manual Status Override -->
        <div class="flex items-center justify-between gap-2 bg-slate-950/60 border border-slate-800 rounded-xl px-3 py-2">
          <span class="text-[11px] text-slate-400 font-medium">{i18n.t('scanner.manualStatus')}</span>
          <div class="flex items-center gap-1.5">
            <button
              onclick={() => setManualStatus(activeSignal, 'known')}
              class="px-2.5 py-1 rounded-lg text-[11px] font-semibold flex items-center gap-1 cursor-pointer border transition-colors {activeSignal.ai_analyzed && activeSignal.ai_status === 'known' ? 'bg-emerald-500/20 text-emerald-300 border-emerald-500/40' : 'bg-slate-900 text-slate-400 border-slate-800 hover:text-slate-200'}"
            >
              <CheckCircle2 class="w-3 h-3" />
              {i18n.t('scanner.markKnown')}
            </button>
            <button
              onclick={() => setManualStatus(activeSignal, 'unknown')}
              class="px-2.5 py-1 rounded-lg text-[11px] font-semibold flex items-center gap-1 cursor-pointer border transition-colors {activeSignal.ai_analyzed && activeSignal.ai_status === 'unknown' ? 'bg-rose-500/20 text-rose-300 border-rose-500/40' : 'bg-slate-900 text-slate-400 border-slate-800 hover:text-slate-200'}"
            >
              <HelpCircle class="w-3 h-3" />
              {i18n.t('scanner.markUnknown')}
            </button>
            <button
              onclick={() => setManualStatus(activeSignal, 'noise')}
              class="px-2.5 py-1 rounded-lg text-[11px] font-semibold flex items-center gap-1 cursor-pointer border transition-colors {activeSignal.ai_analyzed && activeSignal.ai_status === 'noise' ? 'bg-slate-700/70 text-slate-200 border-slate-500/40' : 'bg-slate-900 text-slate-400 border-slate-800 hover:text-slate-200'}"
            >
              <VolumeX class="w-3 h-3" />
              {i18n.t('scanner.markNoise')}
            </button>
          </div>
        </div>

        <!-- Physical Metrics -->
        <div class="grid grid-cols-3 gap-2 text-center">
          <div class="bg-slate-950/80 border border-slate-800 rounded-xl p-2.5">
            <div class="text-[10px] text-slate-500 uppercase">Max / Avg SNR</div>
            <div class="text-xs font-mono font-bold text-emerald-400 mt-0.5">
              +{activeSignal.max_snr?.toFixed(1)} / +{activeSignal.avg_snr?.toFixed(1)} dB
            </div>
          </div>
          <div class="bg-slate-950/80 border border-slate-800 rounded-xl p-2.5">
            <div class="text-[10px] text-slate-500 uppercase">Bandwidth</div>
            <div class="text-xs font-mono font-bold text-slate-200 mt-0.5">
              {(activeSignal.bandwidth_hz / 1000).toFixed(1)} kHz
            </div>
          </div>
          <div class="bg-slate-950/80 border border-slate-800 rounded-xl p-2.5">
            <div class="text-[10px] text-slate-500 uppercase">Detections</div>
            <div class="text-xs font-mono font-bold text-cyan-300 mt-0.5">
              {activeSignal.hit_count}
            </div>
          </div>
        </div>

        <!-- Saved Narrowband Spectrogram (±50 kHz) -->
        <div class="bg-slate-950/80 border border-slate-800 rounded-xl p-3 space-y-2">
          <div class="flex items-center justify-between text-xs font-semibold text-slate-300">
            <span class="flex items-center gap-1.5">
              <Activity class="w-3.5 h-3.5 text-amber-400" />
              {i18n.t('scanner.spectrogramTitle')}
            </span>
            {#if activeSignal.spectrogram_captured_at}
              <span class="text-[10px] font-mono text-slate-500">{formatTime(activeSignal.spectrogram_captured_at)}</span>
            {/if}
          </div>
          {#if isLoadingSpec}
            <div class="h-36 flex items-center justify-center text-xs text-slate-500">Loading...</div>
          {:else if spectrogramSrc}
            <img src={spectrogramSrc} alt="Narrowband Spectrogram" class="w-full rounded-lg border border-slate-800 object-contain max-h-52 bg-black" />
          {:else}
            <div class="h-24 flex items-center justify-center text-xs text-slate-500 border border-dashed border-slate-800 rounded-lg">
              {i18n.t('scanner.noSpectrogram')}
            </div>
          {/if}
        </div>

        <!-- Day × Hour Activity Heatmap -->
        <div class="bg-slate-950/80 border border-slate-800 rounded-xl p-3 space-y-2">
          <div class="flex items-center gap-1.5 text-xs font-semibold text-slate-300">
            <Clock class="w-3.5 h-3.5 text-cyan-400" />
            {i18n.t('scanner.weeklyHeatmap')}
          </div>
          <WeeklyHourlyHeatmap
            weeklyHits={activeSignal.weekly_hourly_hits}
            hourlyHits={activeSignal.hourly_hits}
          />
        </div>

        <!-- AI Analysis Report -->
        <div class="bg-slate-950/80 border border-slate-800 rounded-xl p-3.5 space-y-2">
          <div class="flex items-center justify-between">
            <span class="text-xs font-semibold text-slate-200 flex items-center gap-1.5">
              <Bot class="w-3.5 h-3.5 text-indigo-400" />
              {i18n.t('scanner.aiReport')}
            </span>
            {#if activeSignal.ai_analyzed}
              <span class="text-[10px] font-mono text-slate-400">
                {activeSignal.ai_confidence?.toUpperCase()} · {formatTime(activeSignal.ai_analysis_date)}
              </span>
            {/if}
          </div>
          {#if activeSignal.ai_analysis}
            <div class="prose prose-invert prose-xs max-w-none text-xs text-slate-300 leading-relaxed">
              {@html renderMD(activeSignal.ai_analysis)}
            </div>
          {:else}
            <p class="text-xs text-slate-500">{i18n.t('scanner.noAIYet')}</p>
          {/if}
        </div>
      </div>
    {/if}
  </div>
  {/if}
</div>
