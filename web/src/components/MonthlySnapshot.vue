<script setup>
import { ref, computed, onMounted, watch } from 'vue'
import { api } from '../api'
import { confirm } from '../confirm'
import { fmtMoney } from '../utils'

// 月结快照：把某月结果拍下来，并与上月对比、解释利润为什么变。
//
// 两个关键语义（页面上要让人看得懂）：
//  - 「已结账」= 这个月的数已经定格。之后补录该月单据不会改它，方便对账与复盘。
//  - 「现在实算」= 按当前全部数据重算的结果。两者不同就说明结账后有改动，
//    这正是需要知道的信息，不是 bug。
const props = defineProps({ refreshKey: { type: Number, default: 0 } })
const emit = defineEmits(['notify'])

const month = ref(new Date().toISOString().slice(0, 7))
const data = ref(null)
const history = ref([])
const loading = ref(false)
const saving = ref(false)
const err = ref('')
const note = ref('')

async function load() {
  loading.value = true; err.value = ''
  try {
    const [detail, list] = await Promise.all([
      api.monthlySnapshot(month.value),
      api.monthlySnapshots()
    ])
    data.value = detail
    history.value = list.items || []
  } catch (e) {
    err.value = e.message || '加载失败'
  } finally {
    loading.value = false
  }
}
onMounted(load)
watch(month, load)
watch(() => props.refreshKey, load)

const settled = computed(() => !!data.value?.is_settled)
const live = computed(() => data.value?.live || null)
const snap = computed(() => data.value?.snapshot || null)
const drivers = computed(() => data.value?.drivers || [])
const profitDelta = computed(() => Number(data.value?.profit_delta || 0))

// 结账后数据有改动：实算与快照不一致。只提示「差多少」，不自动改快照。
const drift = computed(() => {
  if (!settled.value || !live.value) return null
  const diff = Math.round((live.value.profit - snap.value.profit) * 100) / 100
  if (Math.abs(diff) < 0.01) return null
  return { profit: diff, sales: Math.round((live.value.sales - snap.value.sales) * 100) / 100 }
})

async function settle() {
  const ok = await confirm({
    title: settled.value ? '重新结账并覆盖快照？' : '确认结账这个月？',
    message: settled.value
      ? '会用当前数据覆盖已有快照，原来的数会被替换。'
      : '结账会把当前数据定格成这个月的结论，之后补录单据不会改动它。',
    confirmText: settled.value ? '覆盖' : '结账'
  })
  if (!ok) return
  saving.value = true
  try {
    await api.settleMonth(month.value, note.value)
    emit('notify', { type: 'ok', text: (settled.value ? '已重新结账 ' : '已结账 ') + month.value })
    note.value = ''
    await load()
  } catch (e) {
    emit('notify', { type: 'error', text: e.message || '结账失败' })
  } finally {
    saving.value = false
  }
}

async function drop(m) {
  const ok = await confirm({
    title: '作废 ' + m + ' 的月结？',
    message: '只删掉这张快照，明细数据完全不动。作废后该月会回到「未结账」。',
    confirmText: '作废'
  })
  if (!ok) return
  try {
    await api.dropMonth(m)
    emit('notify', { type: 'ok', text: '已作废 ' + m })
    if (m === month.value) await load()
    else history.value = (await api.monthlySnapshots()).items || []
  } catch (e) {
    emit('notify', { type: 'error', text: e.message || '作废失败' })
  }
}

function pick(m) { month.value = m }
</script>

<template>
  <section class="ops-section ms-section">
    <div class="ops-section-head">
      <div>
        <h3>月结快照</h3>
        <p>把某个月的经营结果定格下来，并和上个月比一比，看看利润为什么变。</p>
      </div>
      <div class="ms-head-acts">
        <input v-model="month" class="input ms-month" type="month" aria-label="选择月份">
        <button class="btn btn-primary" :disabled="saving || loading" @click="settle">
          <span v-if="saving" class="spin"></span>{{ saving ? '处理中…' : (settled ? '重新结账' : '结账本月') }}
        </button>
      </div>
    </div>

    <div v-if="err" class="card ms-error">{{ err }}</div>
    <div v-else-if="loading && !data" class="card skeleton" style="height: 120px"></div>

    <template v-else-if="data">
      <!-- 状态与核心数字 -->
      <div class="ms-banner card" :class="settled ? 'is-settled' : 'is-open'">
        <div class="ms-banner-main">
          <span class="ms-state">{{ settled ? '已结账' : '未结账' }}</span>
          <span class="ms-banner-text">
            {{ month }} · 成交 {{ (settled ? snap : live).sold_count }} 单
            <template v-if="settled">，快照拍照于 {{ snap?.created_at }}</template>
          </span>
        </div>
        <div v-if="drift" class="ms-drift">
          结账后有改动：利润比快照 {{ drift.profit > 0 ? '多' : '少' }} {{ fmtMoney(Math.abs(drift.profit)) }}
          <span class="ms-drift-hint">（快照不改，重新结账才会更新）</span>
        </div>
      </div>

      <div class="ops-stats ms-kpis">
        <div class="card"><span>销售额</span><b class="num">{{ fmtMoney((settled ? snap : live).sales) }}</b><small>到手 {{ fmtMoney((settled ? snap : live).net) }}</small></div>
        <div class="card"><span>净利润</span><b class="num" :class="(settled ? snap : live).profit >= 0 ? 'pos' : 'neg'">{{ fmtMoney((settled ? snap : live).profit) }}</b><small>利润率 {{ (settled ? snap : live).margin }}%</small></div>
        <div class="card"><span>完全成本</span><b class="num">{{ fmtMoney((settled ? snap : live).cost) }}</b><small>货 {{ fmtMoney((settled ? snap : live).goods) }} · 运费 {{ fmtMoney((settled ? snap : live).shipping) }} · 手续费 {{ fmtMoney((settled ? snap : live).fee) }}</small></div>
        <div class="card"><span>单均利润</span><b class="num">{{ fmtMoney((settled ? snap : live).avg_profit) }}</b><small>{{ (settled ? snap : live).sold_count }} 单</small></div>
      </div>

      <!-- 变动解释 -->
      <div v-if="drivers.length" class="card ms-drivers">
        <div class="ms-drivers-head">
          <div>
            <b>比 {{ data.prev_month }} 变化 {{ profitDelta >= 0 ? '+' : '−' }}{{ fmtMoney(Math.abs(profitDelta)) }}</b>
            <span class="ms-drivers-sub">
              {{ data.prev_source === 'snapshot' ? '按上月快照对比（账已结）' : '按当前数据重算上月后对比' }}
            </span>
          </div>
        </div>
        <div class="ms-driver-list">
          <div v-for="d in drivers" :key="d.key" class="ms-driver">
            <div class="ms-driver-row">
              <span class="ms-driver-label">{{ d.label }}</span>
              <b class="num" :class="d.delta >= 0 ? 'pos' : 'neg'">{{ d.delta >= 0 ? '+' : '−' }}{{ fmtMoney(Math.abs(d.delta)) }}</b>
              <span v-if="d.percent" class="ms-driver-pct">{{ d.percent >= 0 ? '+' : '' }}{{ d.percent }}%</span>
            </div>
            <div class="ms-driver-bar"><i :class="d.delta >= 0 ? 'up' : 'down'" :style="{ width: Math.min(100, Math.abs(d.percent || 0)) + '%' }"></i></div>
            <span class="ms-driver-detail">{{ d.detail }}</span>
          </div>
        </div>
        <p class="ms-drivers-foot">各分项加起来正好等于总变化，不存在「剩下的说不清」。</p>
      </div>
      <div v-else class="card ms-nodata">上个月没有成交数据，暂时无法比较。</div>

      <!-- 备注 -->
      <div class="card ms-note">
        <label>
          <span>结账备注（可选）</span>
          <input v-model="note" class="input" type="text" :placeholder="settled ? (snap?.note || '例如：本月清了积压库存') : '例如：双十一，销量偏高'">
        </label>
        <p class="ms-note-tip">备注会在结账时一并保存，方便以后回看当时发生了什么。</p>
      </div>

      <!-- 历史 -->
      <div v-if="history.length" class="card ms-history">
        <div class="ms-history-head"><b>已结账月份</b><span>点一行切换查看</span></div>
        <div class="ms-history-list">
          <button v-for="h in history" :key="h.id" type="button" class="ms-history-row"
                  :class="{ on: h.month === month }" @click="pick(h.month)">
            <span class="ms-h-month">{{ h.month }}</span>
            <span class="ms-h-num num">{{ fmtMoney(h.sales) }}</span>
            <b class="ms-h-num num" :class="h.profit >= 0 ? 'pos' : 'neg'">{{ fmtMoney(h.profit) }}</b>
            <span class="ms-h-margin">{{ h.margin }}%</span>
            <span class="ms-h-note">{{ h.note }}</span>
            <button type="button" class="btn btn-sm btn-ghost btn-danger ms-h-del"
                    @click.stop="drop(h.month)">作废</button>
          </button>
        </div>
      </div>
    </template>
  </section>
</template>

<style scoped>
.ms-section { display: flex; flex-direction: column; gap: 12px; }
.ms-head-acts { display: flex; gap: 8px; align-items: center; }
.ms-month { width: 150px; }

.ms-banner { padding: 11px 14px; display: flex; flex-direction: column; gap: 6px; }
.ms-banner.is-settled { border-left: 3px solid var(--green); }
.ms-banner.is-open { border-left: 3px solid var(--border-strong); }
.ms-banner-main { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
.ms-state { font-size: calc(11.5px * var(--fs-scale)); padding: 1px 8px; border-radius: 999px; border: 1px solid var(--border); }
.ms-banner.is-settled .ms-state { color: var(--green); border-color: var(--green); }
.ms-banner-text { font-size: calc(12.5px * var(--fs-scale)); color: var(--muted); }
.ms-drift { font-size: calc(12px * var(--fs-scale)); color: #b26a00; }
.ms-drift-hint { color: var(--muted); }

.ms-kpis { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: 10px; }
.ms-kpis .card { padding: 12px 14px; display: flex; flex-direction: column; gap: 3px; }
.ms-kpis span { font-size: calc(12px * var(--fs-scale)); color: var(--muted); }
.ms-kpis b { font-size: calc(18px * var(--fs-scale)); font-weight: 700; }
.ms-kpis small { font-size: calc(11px * var(--fs-scale)); color: var(--muted); }

.ms-drivers { padding: 14px 16px; }
.ms-drivers-head { display: flex; justify-content: space-between; align-items: baseline; gap: 10px; margin-bottom: 12px; }
.ms-drivers-head b { font-size: calc(14px * var(--fs-scale)); }
.ms-drivers-sub { margin-left: 8px; font-size: calc(11.5px * var(--fs-scale)); color: var(--muted); font-weight: 400; }
.ms-driver-list { display: flex; flex-direction: column; gap: 11px; }
.ms-driver { display: flex; flex-direction: column; gap: 3px; }
.ms-driver-row { display: flex; align-items: baseline; gap: 10px; }
.ms-driver-label { min-width: 88px; font-size: calc(12.5px * var(--fs-scale)); }
.ms-driver-pct { font-size: calc(11.5px * var(--fs-scale)); color: var(--muted); }
.ms-driver-bar { height: 5px; border-radius: 3px; background: var(--surface-2, rgba(127, 127, 127, .12)); overflow: hidden; }
.ms-driver-bar i { display: block; height: 100%; border-radius: 3px; }
.ms-driver-bar i.up { background: var(--red, #e5484d); }
.ms-driver-bar i.down { background: var(--green); }
.ms-driver-detail { font-size: calc(11.5px * var(--fs-scale)); color: var(--muted); }
.ms-drivers-foot { margin: 12px 0 0; font-size: calc(11.5px * var(--fs-scale)); color: var(--muted); }

.ms-nodata { padding: 14px 16px; font-size: calc(12.5px * var(--fs-scale)); color: var(--muted); }
.ms-note { padding: 12px 14px; display: flex; flex-direction: column; gap: 5px; }
.ms-note label { display: flex; align-items: center; gap: 10px; font-size: calc(12.5px * var(--fs-scale)); }
.ms-note label span { color: var(--muted); flex: none; }
.ms-note-tip { margin: 0; font-size: calc(11.5px * var(--fs-scale)); color: var(--muted); }

.ms-history { padding: 12px 14px; }
.ms-history-head { display: flex; justify-content: space-between; align-items: baseline; margin-bottom: 8px; }
.ms-history-head b { font-size: calc(13px * var(--fs-scale)); }
.ms-history-head span { font-size: calc(11.5px * var(--fs-scale)); color: var(--muted); }
.ms-history-list { display: flex; flex-direction: column; gap: 4px; }
.ms-history-row { display: grid; grid-template-columns: 84px 1fr 1fr 60px 1fr auto; align-items: center; gap: 10px;
  padding: 7px 9px; border-radius: 8px; border: 1px solid transparent; background: transparent; cursor: pointer; text-align: left; }
.ms-history-row:hover { border-color: var(--border); }
.ms-history-row.on { border-color: var(--blue); background: rgba(48, 128, 255, .06); }
.ms-h-month { font-size: calc(12.5px * var(--fs-scale)); }
.ms-h-num { font-size: calc(12.5px * var(--fs-scale)); text-align: right; }
.ms-h-margin { font-size: calc(11.5px * var(--fs-scale)); color: var(--muted); text-align: right; }
.ms-h-note { font-size: calc(11.5px * var(--fs-scale)); color: var(--muted); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }

@media (max-width: 960px) {
  .ms-kpis { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .ms-history-row { grid-template-columns: 72px 1fr 1fr auto; }
  .ms-h-margin, .ms-h-note { display: none; }
}
@media (max-width: 640px) {
  .ms-head-acts { width: 100%; }
  .ms-month { flex: 1; }
  .ms-kpis { grid-template-columns: minmax(0, 1fr); }
  .ms-note label { flex-direction: column; align-items: stretch; gap: 4px; }
}
</style>
