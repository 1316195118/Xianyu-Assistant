<script setup>
/**
 * 独立更新进度窗口：点「立即更新」即视为确认，窗口打开就开始更新。
 * 窗口内没有任何按钮，只有进度；更新期间不响应遮罩点击与 Esc，防止误关。
 * 失败时右上角出现 ×（Esc / 点遮罩也可关），回到设置重新发起即可重试。
 */
import { ref, computed, onMounted, onUnmounted, nextTick } from 'vue'
import { api } from '../api'
import { maskCloser } from '../maskClose'

const props = defineProps({ initial: { type: Object, default: null } })
const emit = defineEmits(['close'])
const applying = ref(false)
const updErr = ref('')
// 更新进行中不允许关窗：关了轮询就停了，装完也不会自动刷新
const mask = maskCloser(() => { if (!applying.value) close() })
const panelEl = ref(null)
let lastFocus = null

// close 关闭当前浮层或对话框。
function close() { emit('close') }
// onKey 处理键盘交互并执行对应动作。
function onKey(e) {
  if (e.key === 'Escape' && !applying.value) { e.preventDefault(); e.stopPropagation(); close() }
}
onMounted(async () => {
  lastFocus = document.activeElement
  window.addEventListener('keydown', onKey, true)
  doApply()
})
onUnmounted(() => {
  stopProgressPolling()
  window.removeEventListener('keydown', onKey, true)
  try { lastFocus?.focus?.() } catch (e) { /* ignore */ }
})

const target = computed(() => props.initial?.latest || '')
const current = computed(() => props.initial?.current || '')

const progress = ref({
  active: true, stage: 'starting', percent: 2,
  message: `正在准备更新到 v${target.value}…`,
  from: current.value, to: target.value
})
const percent = computed(() => {
  const n = Number(progress.value?.percent)
  return Number.isFinite(n) ? Math.min(100, Math.max(0, Math.round(n))) : 0
})
const isBad = computed(() => progress.value?.stage === 'error')
const isDone = computed(() => progress.value?.stage === 'done')
const stageLabel = computed(() => ({
  starting: '准备更新', downloading: '下载安装包',
  verifying: '安全校验', installing: '安装新版本', restarting: '等待服务恢复',
  done: '更新完成', error: '操作失败'
}[progress.value?.stage] || '更新状态'))
const detail = computed(() => {
  const p = progress.value || {}
  if (p.stage === 'downloading' && Number(p.total_bytes) > 0) {
    return `已下载 ${fmtBytes(p.downloaded_bytes)} / ${fmtBytes(p.total_bytes)}`
  }
  if (p.stage === 'verifying') return '文件下载完成，正在核对发布时的 SHA-256'
  if (p.stage === 'installing') return '校验通过，正在替换程序，请勿关闭容器'
  if (p.stage === 'restarting') return '服务恢复后会自动确认版本并刷新页面'
  if (p.stage === 'done') return '新版本已经运行，页面即将自动刷新'
  if (p.stage === 'error') return updErr.value || '可回到设置重新发起更新'
  return '正在从项目 Release 获取安装包…'
})
const footText = computed(() => isBad.value
  ? '点右上角 × 关闭窗口，回到设置可重新发起更新'
  : '更新过程无需操作，完成后页面会自动刷新')
const steps = [
  { key: 'starting', label: '准备更新' },
  { key: 'downloading', label: '下载安装包' },
  { key: 'verifying', label: '安全校验' },
  { key: 'restarting', label: '安装并重启' }
]
const stepIndex = computed(() => {
  const stage = progress.value?.stage
  if (stage === 'downloading') return 1
  if (stage === 'verifying') return 2
  if (['installing', 'restarting', 'done'].includes(stage)) return 3
  if (stage === 'error') return percent.value >= 92 ? 3 : percent.value >= 8 ? 1 : 0
  return 0
})
function fmtBytes(n) {
  n = Number(n) || 0
  if (n >= 1048576) return (n / 1048576).toFixed(1) + ' MB'
  if (n >= 1024) return (n / 1024).toFixed(1) + ' KB'
  return Math.round(n) + ' B'
}

let progressTimer = null
let pollBusy = false
// poll 轮询远程任务状态直到结束或超时。
async function poll() {
  if (pollBusy) return
  pollBusy = true
  try {
    const p = await api.updateProgress()
    if (p && (p.active || p.stage)) progress.value = p
  } catch (e) { /* 服务重启期间短暂断开是正常的 */ }
  finally { pollBusy = false }
}
// startPolling 先拉一次进度，再按 650ms 轮询。
function startPolling() { stopPolling(); poll(); progressTimer = setInterval(poll, 650) }
// stopPolling 停止进度轮询并清掉定时器。
function stopPolling() { if (progressTimer) { clearInterval(progressTimer); progressTimer = null } }

// waitNewVersion 等待服务恢复并确认跑起指定版本，最多 90 秒。
async function waitNewVersion(expect) {
  const end = Date.now() + 90000
  while (Date.now() < end) {
    await new Promise((r) => setTimeout(r, 1500))
    const left = Math.max(0, Math.ceil((end - Date.now()) / 1000))
    progress.value = {
      ...(progress.value || {}), active: true, stage: 'restarting',
      message: `新版本正在启动，等待服务恢复…（最多 ${left} 秒）`,
      percent: Math.max(96, percent.value)
    }
    try {
      const res = await fetch('/api/health', { cache: 'no-store' })
      if (!res.ok) continue
      const j = await res.json()
      if (String(j.version || '') === String(expect)) return true
    } catch (e) { /* 重启中连不上是正常的 */ }
  }
  return false
}

// doApply 触发更新、打开进度并把焦点移进面板。
async function doApply() {
  if (applying.value || !target.value) return
  applying.value = true
  updErr.value = ''
  progress.value = { active: true, stage: 'starting', percent: 2, message: `正在准备更新到 v${target.value}…`, from: current.value, to: target.value }
  // 窗口内没有别的可聚焦元素，把焦点接到窗口面板上，Tab 仍留在窗口内
  await nextTick()
  panelEl.value?.focus?.()
  startPolling()
  try {
    await api.updateApply()
    progress.value = { ...(progress.value || {}), active: true, stage: 'restarting', percent: 96, message: '安装包已就绪，正在重启服务…' }
    if (!await waitNewVersion(target.value)) {
      updErr.value = '没等到新版本启动。请刷新页面确认；若仍是旧版本，可到容器里执行 systemctl status xianyu-stat 查看原因。'
      progress.value = { ...(progress.value || {}), active: false, stage: 'error', percent: 100, message: updErr.value }
      stopPolling(); applying.value = false
      return
    }
    stopPolling()
    progress.value = { ...(progress.value || {}), active: false, stage: 'done', percent: 100, message: '更新完成，正在刷新页面…' }
    setTimeout(() => { try { location.reload() } catch (e) { /* ignore */ } }, 1800)
  } catch (e) {
    stopPolling()
    updErr.value = e.message || '更新失败'
    applying.value = false
    progress.value = { ...(progress.value || {}), active: false, stage: 'error', percent: 100, message: '更新失败：' + updErr.value }
  }
}
</script>

<template>
  <Teleport to="body">
    <div class="modal-mask" @pointerdown="mask.onPointerDown" @click="mask.onClick">
      <div ref="panelEl" class="modal progress-window" role="dialog" tabindex="-1" aria-modal="true" aria-labelledby="xy-progress-title">
        <div class="modal-head">
          <h3 id="xy-progress-title">更新进度</h3>
          <button v-if="!applying" class="x" aria-label="关闭进度窗口" @click="close">×</button>
        </div>
        <div class="modal-body progress-body">
          <div class="upd-progress" :class="{ done: isDone, bad: isBad }"
               role="region" aria-label="更新进度">
            <div class="upd-progress-top">
              <span class="upd-progress-mark" aria-hidden="true">
                <svg v-if="isBad" width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round"><path d="M12 8v5"/><path d="M12 17h.01"/><circle cx="12" cy="12" r="9"/></svg>
                <svg v-else-if="isDone" width="19" height="19" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.6" stroke-linecap="round" stroke-linejoin="round"><path d="m5 12 4.4 4.4L19 7"/></svg>
                <span v-else class="upd-progress-orbit"></span>
              </span>
              <div class="upd-progress-copy">
                <div class="upd-progress-kicker">{{ stageLabel }}</div>
                <div class="upd-progress-title" role="status" aria-live="polite">{{ progress.message }}</div>
                <div class="upd-progress-detail">{{ detail }}</div>
              </div>
              <div class="upd-progress-percent" aria-hidden="true"><b class="num">{{ percent }}</b><small>%</small></div>
            </div>
            <div class="upd-progress-track" role="progressbar" aria-label="安装进度"
                 aria-valuemin="0" aria-valuemax="100" :aria-valuenow="percent"
                 :aria-valuetext="progress.message + '，' + percent + '%'">
              <i :style="{ width: percent + '%' }"></i>
            </div>
            <div class="upd-stages">
              <div v-for="(s, i) in steps" :key="s.key" class="upd-stage"
                   :class="{ active: i === stepIndex, complete: i < stepIndex || isDone, current: i === stepIndex && !isDone && !isBad, bad: i === stepIndex && isBad }">
                <span class="upd-stage-line" aria-hidden="true"></span>
                <span class="upd-stage-label">{{ s.label }}</span>
              </div>
            </div>
          </div>
          <div class="progress-foot muted">{{ footText }}</div>
        </div>
      </div>
    </div>
  </Teleport>
</template>
