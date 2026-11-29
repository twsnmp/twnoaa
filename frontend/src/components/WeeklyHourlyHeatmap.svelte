<script>
  import { onMount, onDestroy } from 'svelte'
  import * as echarts from 'echarts'
  import { i18n } from '../i18n.svelte.js'

  let {
    weeklyHits = null,
    hourlyHits = null
  } = $props()

  let chartContainer = $state(null)
  let chartInstance = null
  let resizeObserver = null

  const hasWeeklyData = $derived.by(() => {
    if (!Array.isArray(weeklyHits) || weeklyHits.length !== 7) return false
    for (let d = 0; d < 7; d++) {
      const row = weeklyHits[d]
      if (!Array.isArray(row)) continue
      for (let h = 0; h < 24; h++) {
        if ((row[h] || 0) > 0) return true
      }
    }
    return false
  })

  // Display order: top row = Mon (1), ..., bottom row = Sun (0)
  // In ECharts yAxis category, index 0 is at the bottom, so reverse: [Sun, Sat, Fri, Thu, Wed, Tue, Mon]
  const dayOrder = [0, 6, 5, 4, 3, 2, 1]

  function getDayLabels() {
    if (i18n.currentLocale === 'ja') {
      return ['日', '土', '金', '木', '水', '火', '月']
    }
    return ['Sun', 'Sat', 'Fri', 'Thu', 'Wed', 'Tue', 'Mon']
  }

  function buildHeatmapOption() {
    const hours = Array.from({ length: 24 }, (_, i) => String(i).padStart(2, '0'))
    const days = getDayLabels()
    const data = []
    let maxCount = 1

    dayOrder.forEach((weekdayIdx, yIdx) => {
      const row = weeklyHits?.[weekdayIdx] || []
      for (let h = 0; h < 24; h++) {
        const val = row[h] || 0
        if (val > maxCount) maxCount = val
        data.push([h, yIdx, val])
      }
    })

    return {
      backgroundColor: 'transparent',
      tooltip: {
        position: 'top',
        backgroundColor: 'rgba(15, 23, 42, 0.96)',
        borderColor: '#334155',
        borderWidth: 1,
        textStyle: { color: '#f8fafc', fontSize: 11 },
        formatter: (params) => {
          const [h, yIdx, val] = params.value
          const dayName = days[yIdx]
          const hh = String(h).padStart(2, '0')
          return `<div class="font-mono">${dayName} ${hh}:00–${hh}:59<br/><b style="color:#67e8f9">${val}</b> hits</div>`
        }
      },
      grid: {
        top: 6,
        left: 32,
        right: 10,
        bottom: 22
      },
      xAxis: {
        type: 'category',
        data: hours,
        splitArea: { show: false },
        axisLine: { lineStyle: { color: '#334155' } },
        axisLabel: {
          color: '#64748b',
          fontSize: 9,
          interval: 2
        }
      },
      yAxis: {
        type: 'category',
        data: days,
        splitArea: { show: false },
        axisLine: { lineStyle: { color: '#334155' } },
        axisLabel: {
          color: '#94a3b8',
          fontSize: 10
        }
      },
      visualMap: {
        min: 0,
        max: maxCount,
        show: false,
        inRange: {
          color: ['#0f172a', '#164e63', '#0891b2', '#06b6d4', '#10b981', '#f59e0b']
        }
      },
      series: [
        {
          name: 'Hits',
          type: 'heatmap',
          data,
          itemStyle: {
            borderColor: '#020617',
            borderWidth: 1.5,
            borderRadius: 2
          },
          emphasis: {
            itemStyle: {
              borderColor: '#ffffff',
              borderWidth: 1.5
            }
          }
        }
      ]
    }
  }

  function initOrUpdate() {
    if (!hasWeeklyData || !chartContainer) {
      if (chartInstance) {
        chartInstance.dispose()
        chartInstance = null
      }
      return
    }
    if (!chartInstance) {
      chartInstance = echarts.init(chartContainer, 'dark', { renderer: 'canvas' })
    }
    chartInstance.setOption(buildHeatmapOption(), true)
  }

  onMount(() => {
    initOrUpdate()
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
    weeklyHits
    hasWeeklyData
    i18n.currentLocale
    chartContainer
    initOrUpdate()
  })
</script>

{#if hasWeeklyData}
  <div bind:this={chartContainer} class="w-full h-36"></div>
{:else if hourlyHits}
  {@const maxH = Math.max(1, ...hourlyHits)}
  <div class="space-y-1.5">
    <div class="flex items-end gap-0.5 h-14 pt-1">
      {#each hourlyHits as cnt, hr}
        <div class="flex-1 flex flex-col items-center gap-0.5 h-full justify-end" title="{hr}:00 -> {cnt} hits">
          <div
            class="w-full rounded-t bg-cyan-500/70 min-h-[2px]"
            style="height: {cnt > 0 ? Math.max(10, (cnt / maxH) * 100) : 4}%; opacity: {cnt > 0 ? 1 : 0.2}"
          ></div>
        </div>
      {/each}
    </div>
    <div class="flex justify-between text-[9px] font-mono text-slate-500">
      <span>00h</span><span>06h</span><span>12h</span><span>18h</span><span>23h</span>
    </div>
    <p class="text-[10px] text-slate-500">{i18n.t('scanner.weeklyHeatmapNoData')}</p>
  </div>
{/if}
