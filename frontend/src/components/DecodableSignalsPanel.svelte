<script>
  import { onMount } from 'svelte'
  import {
    Play, Square, Search, CheckCircle2, HelpCircle, Bookmark,
    MapPin, FileText, Radio, Activity, Sparkles
  } from '@lucide/svelte'
  import { i18n } from '../i18n.svelte.js'

  let {
    signals = [],
    decoderStatus = { state: 'idle' },
    onAction = () => {},
    onOpenDataTab = () => {}
  } = $props()

  let catalog = $state([])
  let probingKey = $state('')
  let monitors = $state([])

  const monitorSet = $derived(new Set(monitors.filter((m) => m.enabled).map((m) => m.id)))

  const decodableSignals = $derived.by(() => {
    const list = signals.filter((s) =>
      s.decoder_id ||
      s.decode_status === 'verified' ||
      s.decode_status === 'candidate' ||
      (s.freq_hz >= 1089800000 && s.freq_hz <= 1090200000) ||
      (s.freq_hz >= 144625000 && s.freq_hz <= 144675000) ||
      (s.freq_hz >= 144375000 && s.freq_hz <= 144405000) ||
      (s.freq_hz >= 144785000 && s.freq_hz <= 144815000)
    )
    const rank = (s) => {
      if (s.decode_status === 'verified') return 0
      if (s.decode_status === 'candidate') return 1
      return 2
    }
    return [...list].sort((a, b) => {
      const r = rank(a) - rank(b)
      if (r !== 0) return r
      return (b.probe_confidence || b.decoder_match_score || 0) - (a.probe_confidence || a.decoder_match_score || 0)
    })
  })

  function inferDecoderID(sig) {
    if (sig.decoder_id) return sig.decoder_id
    if (sig.freq_hz >= 1089800000 && sig.freq_hz <= 1090200000) return 'adsb'
    return 'aprs_terrestrial'
  }

  function formatTime(ts) {
    if (!ts) return '-'
    const d = new Date(ts)
    if (isNaN(d.getTime())) return '-'
    return d.toLocaleString(i18n.currentLocale === 'ja' ? 'ja-JP' : 'en-US', {
      month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit'
    })
  }

  async function loadCatalogAndMonitors() {
    if (!window.go?.main?.App) return
    try {
      const [cat, mons] = await Promise.all([
        window.go.main.App.GetDecoderCatalog?.(),
        window.go.main.App.GetDecoderMonitors?.()
      ])
      if (Array.isArray(cat)) catalog = cat
      if (Array.isArray(mons)) monitors = mons
    } catch (err) {
      console.error('Failed to load decoder catalog:', err)
    }
  }

  onMount(loadCatalogAndMonitors)

  async function runProbe(decoderID, freqHz) {
    if (!window.go?.main?.App?.ProbeSignalDecoder) return
    probingKey = `${decoderID}_${freqHz}`
    try {
      const res = await window.go.main.App.ProbeSignalDecoder(decoderID, freqHz, 4)
      if (res?.ok) {
        const pct = Math.round((res.confidence || 0) * 100)
        onAction(`${(freqHz / 1e6).toFixed(3)} MHz: ${res.status} (${pct}%)`, 'info')
      } else {
        const err = res?.error || 'Probe failed'
        if (err.toLowerCase().includes('satellite recording')) {
          onAction(i18n.t('scanner.decoderDeferredRecording'), 'warn')
        } else {
          onAction(err, 'error')
        }
      }
    } finally {
      probingKey = ''
    }
  }

  async function startDecode(decoderID, freqHz) {
    if (!window.go?.main?.App?.StartDecoderCapture) return
    const msg = await window.go.main.App.StartDecoderCapture(decoderID, freqHz)
    if (typeof msg === 'string' && msg.startsWith('Failed to start decoder:')) {
      if (msg.toLowerCase().includes('satellite recording')) {
        onAction(i18n.t('scanner.decoderDeferredRecording'), 'warn')
      } else {
        onAction(msg, 'error')
      }
      return
    }
    onAction(msg, 'info')
    onOpenDataTab()
  }

  async function stopDecode() {
    if (!window.go?.main?.App?.StopDecoderCapture) return
    const msg = await window.go.main.App.StopDecoderCapture()
    onAction(msg)
  }

  async function toggleMonitor(decoderID, freqHz, label) {
    if (!window.go?.main?.App?.ToggleDecoderMonitor) return
    const id = String(freqHz)
    const next = !monitorSet.has(id)
    const msg = await window.go.main.App.ToggleDecoderMonitor(decoderID, freqHz, label, next)
    onAction(msg)
    await loadCatalogAndMonitors()
  }

  function freqRegionHint(decId, freqHz) {
    if (decId !== 'aprs_terrestrial') return ''
    if (freqHz === 144640000 || freqHz === 144660000) return 'JP'
    if (freqHz === 144390000) return 'US'
    if (freqHz === 144800000) return 'EU'
    return ''
  }

  const isDecoding = $derived(decoderStatus?.state === 'decoding' || decoderStatus?.state === 'probing')
</script>

<div class="flex flex-col gap-3 h-full overflow-hidden">
  <!-- Quick-Start Known Frequencies (always accessible even if sweep missed short bursts) -->
  <div class="bg-slate-900/70 border border-slate-800 rounded-xl p-3 shrink-0">
    <div class="flex items-center gap-2 mb-2">
      <Sparkles class="w-3.5 h-3.5 text-cyan-400" />
      <span class="text-xs font-bold text-slate-200">{i18n.t('scanner.decodablePresetsTitle')}</span>
      <span class="text-[11px] text-slate-400">{i18n.t('scanner.decodablePresetsHint')}</span>
    </div>
    <div class="flex flex-wrap gap-2">
      {#each catalog as dec}
        {#each dec.target_freqs_hz as freq}
          {@const key = `${dec.id}_${freq}`}
          <div class="flex items-center gap-2 bg-slate-950/80 border border-slate-800 rounded-lg px-2.5 py-1.5">
            <div class="flex items-center gap-1.5">
              <Radio class="w-3.5 h-3.5 text-emerald-400" />
              <span class="font-mono text-xs font-semibold text-cyan-300">{(freq / 1e6).toFixed(3)} MHz</span>
              {#if freqRegionHint(dec.id, freq)}
                <span class="px-1 py-0 rounded text-[9px] font-bold bg-slate-800 text-slate-300 border border-slate-700">{freqRegionHint(dec.id, freq)}</span>
              {/if}
              <span class="text-[10px] text-slate-400">{dec.display_name}</span>
            </div>
            <button
              onclick={() => runProbe(dec.id, freq)}
              disabled={probingKey !== ''}
              class="px-2 py-0.5 rounded bg-slate-800 hover:bg-slate-700 disabled:opacity-40 text-[10px] font-semibold text-amber-300 flex items-center gap-1 cursor-pointer"
            >
              <Search class="w-2.5 h-2.5" />
              {probingKey === key ? '...' : i18n.t('scanner.quickProbe')}
            </button>
            <button
              onclick={() => startDecode(dec.id, freq)}
              disabled={decoderStatus?.state === 'decoding' && decoderStatus?.decoder_id === dec.id && decoderStatus?.freq_hz === freq}
              class="px-2 py-0.5 rounded bg-emerald-600 hover:bg-emerald-500 disabled:opacity-40 text-[10px] font-semibold text-white flex items-center gap-1 cursor-pointer"
            >
              <Play class="w-2.5 h-2.5" />
              {i18n.t('scanner.receiveNow')}
            </button>
          </div>
        {/each}
      {/each}
    </div>
  </div>

  <!-- Detected & Verified Decodable Signals Table -->
  <div class="flex-1 bg-slate-900/70 border border-slate-800 rounded-xl overflow-auto">
    <table class="w-full text-left border-collapse text-xs">
      <thead class="sticky top-0 bg-slate-900/95 border-b border-slate-800 text-[11px] text-slate-400">
        <tr>
          <th class="px-3 py-2 font-semibold">{i18n.t('scanner.colFreq')}</th>
          <th class="px-3 py-2 font-semibold">{i18n.t('scanner.colType')}</th>
          <th class="px-3 py-2 font-semibold">{i18n.t('scanner.colVerifyStatus')}</th>
          <th class="px-3 py-2 font-semibold text-right">SNR</th>
          <th class="px-3 py-2 font-semibold">{i18n.t('scanner.colOutputKind')}</th>
          <th class="px-3 py-2 font-semibold">{i18n.t('scanner.colLastSeen')}</th>
          <th class="px-3 py-2 font-semibold text-right">{i18n.t('scanner.colActions')}</th>
        </tr>
      </thead>
      <tbody class="divide-y divide-slate-800/60">
        {#if decodableSignals.length === 0}
          <tr>
            <td colspan="7" class="px-4 py-10 text-center text-slate-500 text-xs">
              {i18n.t('scanner.noDecodableSignals')}
            </td>
          </tr>
        {/if}
        {#each decodableSignals as sig (sig.id)}
          {@const decId = inferDecoderID(sig)}
          {@const key = `${decId}_${sig.freq_hz}`}
          {@const isMon = monitorSet.has(String(sig.freq_hz))}
          <tr class="hover:bg-slate-800/40 transition-colors">
            <td class="px-3 py-2 font-mono font-semibold text-cyan-300">{(sig.freq_hz / 1e6).toFixed(4)} MHz</td>
            <td class="px-3 py-2 text-slate-200">
              {sig.logic_label || sig.ai_label || decId}
            </td>
            <td class="px-3 py-2">
              {#if sig.decode_status === 'verified'}
                <span class="inline-flex items-center gap-1 px-2 py-0.5 rounded-full text-[10px] font-bold bg-emerald-500/20 text-emerald-300 border border-emerald-500/40">
                  <CheckCircle2 class="w-3 h-3" />
                  {i18n.t('scanner.verified')}
                </span>
              {:else}
                <span class="inline-flex items-center gap-1 px-2 py-0.5 rounded-full text-[10px] font-bold bg-amber-500/15 text-amber-300 border border-amber-500/30">
                  <HelpCircle class="w-3 h-3" />
                  {i18n.t('scanner.candidate')}
                </span>
              {/if}
            </td>
            <td class="px-3 py-2 font-mono text-right text-slate-300">
              {sig.max_snr ? `${sig.max_snr.toFixed(1)} dB` : '-'}
            </td>
            <td class="px-3 py-2">
              <span class="inline-flex items-center gap-1 text-[11px] text-slate-300">
                {#if (sig.output_kind || 'map') === 'map'}
                  <MapPin class="w-3 h-3 text-cyan-400" /> Map
                {:else}
                  <FileText class="w-3 h-3 text-slate-400" /> {sig.output_kind}
                {/if}
              </span>
            </td>
            <td class="px-3 py-2 text-[11px] text-slate-400 font-mono">{formatTime(sig.last_seen)}</td>
            <td class="px-3 py-2 text-right">
              <div class="inline-flex items-center gap-1.5">
                <button
                  onclick={() => runProbe(decId, sig.freq_hz)}
                  disabled={probingKey !== ''}
                  class="px-2 py-1 rounded-lg bg-slate-800 hover:bg-slate-700 disabled:opacity-40 text-[10px] font-semibold text-amber-300 cursor-pointer"
                >
                  {probingKey === key ? '...' : i18n.t('scanner.quickProbe')}
                </button>
                <button
                  onclick={() => startDecode(decId, sig.freq_hz)}
                  disabled={decoderStatus?.state === 'decoding' && decoderStatus?.decoder_id === decId && decoderStatus?.freq_hz === sig.freq_hz}
                  class="px-2.5 py-1 rounded-lg bg-emerald-600 hover:bg-emerald-500 disabled:opacity-40 text-[10px] font-semibold text-white cursor-pointer"
                >
                  {i18n.t('scanner.receiveNow')}
                </button>
                <button
                  onclick={() => toggleMonitor(decId, sig.freq_hz, sig.logic_label || decId)}
                  class="px-2 py-1 rounded-lg border text-[10px] font-semibold cursor-pointer
                    {isMon ? 'bg-cyan-500/20 text-cyan-300 border-cyan-500/40' : 'bg-slate-900 text-slate-400 border-slate-700 hover:text-slate-200'}"
                  title={i18n.t('scanner.idleMonitorToggle')}
                >
                  <Bookmark class="w-3 h-3 inline" />
                </button>
              </div>
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  </div>
</div>
