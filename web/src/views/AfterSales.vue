<script setup>
import { ref, computed, onMounted, onActivated, watch } from 'vue'
import { api } from '../api'
import { confirm } from '../confirm'
import { fmtMoney } from '../utils'

// 售后退款 / 退货登记。
//
// 重要口径（页面上也要明说）：这里的退款金额**不会**冲减利润、成本和库存，
// 只是把「这笔钱退回去了」记下来，方便自己对账、复盘退款率。
// 后端同样不把售后参与任何核算（见 server/after_sales.go 的说明）。
const props = defineProps({
  refreshKey: { type: Number, default: 0 }
})
const emit = defineEmits(['notify'])

const loading = ref(true)
const err = ref('')
const list = ref([])
const summary = ref({ total: 0, refund_total: 0, return_qty: 0, by_status: {} })
const statusFilter = ref('')

const KIND_LABEL = { refund: '仅退款', return: '仅退货', both: '退款+退货' }
const STATUS_LABEL = { open: '待处理', refunded: '已退款', returned: '已退货', closed: '已了结' }
const STATUS_TONE = { open: 'warn', refunded: 'info', returned: 'info', closed: 'ok' }

const editorOpen = ref(false)
const editingId = ref(0)
const saving = ref(false)
const form = ref({ item_id: 0, kind: 'refund', status: 'open', amount: 0, return_qty: 0, reason: '', note: '', happened_at: '' })

let loadedAt = 0
async function load() {
  loadedAt = Date.now()
  loading.value = true; err.value = ''
  try {
    const params = {}
    if (statusFilter.value) params.status = statusFilter.value
    const res = await api.afterSales(params)
    list.value = res.items || []
    summary.value = res.summary || { total: 0, refund_total: 0, return_qty: 0, by_status: {} }
  } catch (e) {
    err.value = e.message || '加载失败'
  } finally {
    loading.value = false
  }
}
onMounted(load)
onActivated(() => { if (Date.now() - loadedAt > 800) load() })
watch(() => props.refreshKey, load)
watch(statusFilter, load)

const totalRefund = computed(() => Number(summary.value.refund_total || 0))
const totalReturns = computed(() => Number(summary.value.return_qty || 0))

function openCreate() {
  editingId.value = 0
  form.value = { item_id: 0, kind: 'refund', status: 'open', amount: 0, return_qty: 0, reason: '', note: '', happened_at: '' }
  editorOpen.value = true
}
function openEdit(row) {
  editingId.value = row.id
  form.value = {
    item_id: row.item_id || 0, kind: row.kind || 'refund', status: row.status || 'open',
    amount: Number(row.amount || 0), return_qty: Number(row.return_qty || 0),
    reason: row.reason || '', note: row.note || '', happened_at: row.happened_at || ''
  }
  editorOpen.value = true
}

async function save() {
  const f = form.value
  if (!(Number(f.amount) > 0) && !(Number(f.return_qty) > 0)) {
    emit('notify', { type: 'warn', text: '退款金额和退回件数至少填一个' })
    return
  }
  saving.value = true
  try {
    const payload = {
      item_id: Number(f.item_id) || 0,
      kind: f.kind,
      status: f.status,
      amount: Number(f.amount) || 0,
      return_qty: Number(f.return_qty) || 0,
      reason: f.reason,
      note: f.note,
      happened_at: f.happened_at
    }
    if (editingId.value) await api.updateAfterSale(editingId.value, payload)
    else await api.createAfterSale(payload)
    editorOpen.value = false
    emit('notify', { type: 'ok', text: editingId.value ? '售后记录已更新' : '售后记录已保存' })
    await load()
  } catch (e) {
    emit('notify', { type: 'error', text: e.message || '保存失败' })
  } finally {
    saving.value = false
  }
}

async function remove(row) {
  const ok = await confirm({
    title: '删除这条售后记录？',
    message: '删除只是去掉这条登记，不影响明细本身的金额与利润。',
    confirmText: '删除'
  })
  if (!ok) return
  try {
    await api.deleteAfterSale(row.id)
    emit('notify', { type: 'ok', text: '已删除' })
    await load()
  } catch (e) {
    emit('notify', { type: 'error', text: e.message || '删除失败' })
  }
}
</script>

<template>
  <div class="page after-sales">
    <header class="as-head">
      <div>
        <h1 class="as-title">售后登记</h1>
        <p class="as-sub">记录退款与退货。这些钱只是登记在这里，<b>不会</b>冲减利润、成本和库存。</p>
      </div>
      <div class="as-head-acts">
        <select v-model="statusFilter" class="input as-filter" aria-label="按状态筛选">
          <option value="">全部状态</option>
          <option value="open">待处理</option>
          <option value="refunded">已退款</option>
          <option value="returned">已退货</option>
          <option value="closed">已了结</option>
        </select>
        <button class="btn btn-primary" @click="openCreate">登记售后</button>
      </div>
    </header>

    <div class="as-stats">
      <div class="card as-stat">
        <span class="as-stat-label">退款总额</span>
        <b class="as-stat-value num">{{ fmtMoney(totalRefund) }}</b>
        <span class="as-stat-hint">仅登记，未冲减利润</span>
      </div>
      <div class="card as-stat">
        <span class="as-stat-label">退货件数</span>
        <b class="as-stat-value num">{{ totalReturns }}</b>
        <span class="as-stat-hint">仅登记，未回补库存</span>
      </div>
      <div class="card as-stat">
        <span class="as-stat-label">记录笔数</span>
        <b class="as-stat-value num">{{ summary.total || 0 }}</b>
        <span class="as-stat-hint">含已了结</span>
      </div>
    </div>

    <div v-if="err" class="card as-error">{{ err }}</div>

    <div v-else-if="loading" class="card as-loading">加载中…</div>

    <div v-else-if="!list.length" class="card empty">
      <div class="empty-title">还没有售后记录</div>
      <div class="empty-sub">买家退款、退货时在这里登记一笔，方便月底对账</div>
      <button class="btn btn-primary" @click="openCreate">登记第一笔售后</button>
    </div>

    <div v-else class="as-list">
      <div v-for="row in list" :key="row.id" class="card as-row">
        <div class="as-row-main">
          <div class="as-row-title">
            <span class="as-badge" :class="'is-' + STATUS_TONE[row.status]">{{ STATUS_LABEL[row.status] || row.status }}</span>
            <span class="as-kind">{{ KIND_LABEL[row.kind] || row.kind }}</span>
            <b v-if="row.product" class="as-product">{{ row.product }}</b>
            <span v-else class="as-product as-product-empty">未关联明细</span>
          </div>
          <div class="as-row-nums">
            <span v-if="row.amount > 0">退款 <b class="num">{{ fmtMoney(row.amount) }}</b></span>
            <span v-if="row.return_qty > 0">退货 <b class="num">{{ row.return_qty }}</b> 件</span>
          </div>
          <div v-if="row.reason || row.note" class="as-row-note">
            <span v-if="row.reason">{{ row.reason }}</span>
            <span v-if="row.note" class="as-note-extra">{{ row.note }}</span>
          </div>
        </div>
        <div class="as-row-side">
          <span class="as-time">{{ row.happened_at || row.created_at }}</span>
          <div class="as-row-acts">
            <button class="btn btn-sm btn-ghost" @click="openEdit(row)">编辑</button>
            <button class="btn btn-sm btn-ghost btn-danger" @click="remove(row)">删除</button>
          </div>
        </div>
      </div>
    </div>

    <!-- 登记 / 编辑弹窗 -->
    <Teleport to="body">
      <div v-if="editorOpen" class="as-mask" @click.self="editorOpen = false">
        <div class="card as-panel" role="dialog" aria-modal="true">
          <h2 class="as-panel-title">{{ editingId ? '编辑售后记录' : '登记售后' }}</h2>
          <p class="as-panel-tip">退款金额只做登记，不会改动明细的销售额、利润或在库成本。</p>

          <div class="as-form">
            <label class="as-field">
              <span>类型</span>
              <select v-model="form.kind" class="input">
                <option value="refund">仅退款</option>
                <option value="return">仅退货</option>
                <option value="both">退款 + 退货</option>
              </select>
            </label>
            <label class="as-field">
              <span>状态</span>
              <select v-model="form.status" class="input">
                <option value="open">待处理</option>
                <option value="refunded">已退款</option>
                <option value="returned">已退货</option>
                <option value="closed">已了结</option>
              </select>
            </label>
            <label class="as-field">
              <span>退款金额</span>
              <input v-model.number="form.amount" class="input num" type="number" min="0" step="0.01" placeholder="0.00">
            </label>
            <label class="as-field">
              <span>退回件数</span>
              <input v-model.number="form.return_qty" class="input num" type="number" min="0" step="1" placeholder="0">
            </label>
            <label class="as-field as-field-wide">
              <span>关联明细编号（可不填）</span>
              <input v-model.number="form.item_id" class="input num" type="number" min="0" step="1" placeholder="留空表示不挂具体单据">
            </label>
            <label class="as-field as-field-wide">
              <span>原因</span>
              <input v-model="form.reason" class="input" type="text" placeholder="例如：买家不想要了 / 商品有瑕疵">
            </label>
            <label class="as-field as-field-wide">
              <span>备注</span>
              <input v-model="form.note" class="input" type="text" placeholder="选填">
            </label>
            <label class="as-field as-field-wide">
              <span>发生时间（可不填）</span>
              <input v-model="form.happened_at" class="input" type="text" placeholder="例如 2026-05-12 14:30">
            </label>
          </div>

          <div class="as-panel-acts">
            <button class="btn btn-ghost" @click="editorOpen = false">取消</button>
            <button class="btn btn-primary" :disabled="saving" @click="save">{{ saving ? '保存中…' : '保存' }}</button>
          </div>
        </div>
      </div>
    </Teleport>
  </div>
</template>

<style scoped>
.after-sales { padding: 18px 20px 40px; }
.as-head { display: flex; align-items: flex-start; justify-content: space-between; gap: 16px; flex-wrap: wrap; margin-bottom: 14px; }
.as-title { font-size: calc(19px * var(--fs-scale)); font-weight: 700; margin: 0; }
.as-sub { margin: 4px 0 0; color: var(--muted); font-size: calc(12.5px * var(--fs-scale)); }
.as-head-acts { display: flex; gap: 8px; align-items: center; }
.as-filter { width: auto; min-width: 120px; }

.as-stats { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 10px; margin-bottom: 14px; }
.as-stat { padding: 12px 14px; display: flex; flex-direction: column; gap: 2px; }
.as-stat-label { font-size: calc(12px * var(--fs-scale)); color: var(--muted); }
.as-stat-value { font-size: calc(20px * var(--fs-scale)); font-weight: 700; }
.as-stat-hint { font-size: calc(11px * var(--fs-scale)); color: var(--muted); }

.as-list { display: flex; flex-direction: column; gap: 8px; }
.as-row { display: flex; justify-content: space-between; gap: 14px; padding: 12px 14px; }
.as-row-main { min-width: 0; display: flex; flex-direction: column; gap: 5px; }
.as-row-title { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.as-product { font-size: calc(13.5px * var(--fs-scale)); }
.as-product-empty { color: var(--muted); font-weight: 400; }
.as-kind { font-size: calc(12px * var(--fs-scale)); color: var(--muted); }
.as-badge { font-size: calc(11px * var(--fs-scale)); padding: 1px 7px; border-radius: 999px; border: 1px solid var(--border); }
.as-badge.is-warn { color: #b26a00; border-color: #e6b463; background: rgba(230, 180, 99, .12); }
.as-badge.is-info { color: var(--blue); border-color: var(--blue); background: rgba(48, 128, 255, .1); }
.as-badge.is-ok { color: var(--green); border-color: var(--green); background: rgba(48, 180, 120, .1); }
.as-row-nums { display: flex; gap: 12px; font-size: calc(12.5px * var(--fs-scale)); color: var(--muted); }
.as-row-nums b { color: var(--text); }
.as-row-note { font-size: calc(12px * var(--fs-scale)); color: var(--muted); display: flex; gap: 8px; }
.as-note-extra { opacity: .8; }
.as-row-side { display: flex; flex-direction: column; align-items: flex-end; justify-content: space-between; gap: 6px; flex: none; }
.as-time { font-size: calc(11.5px * var(--fs-scale)); color: var(--muted); white-space: nowrap; }
.as-row-acts { display: flex; gap: 6px; }

.as-mask { position: fixed; inset: 0; background: rgba(0, 0, 0, .42); display: flex; align-items: center; justify-content: center; z-index: 60; padding: 18px; }
.as-panel { width: min(560px, 100%); max-height: 88vh; overflow: auto; padding: 18px 18px 14px; }
.as-panel-title { margin: 0 0 4px; font-size: calc(16px * var(--fs-scale)); }
.as-panel-tip { margin: 0 0 14px; font-size: calc(12px * var(--fs-scale)); color: var(--muted); }
.as-form { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; }
.as-field { display: flex; flex-direction: column; gap: 4px; font-size: calc(12px * var(--fs-scale)); color: var(--muted); }
.as-field-wide { grid-column: 1 / -1; }
.as-panel-acts { display: flex; justify-content: flex-end; gap: 8px; margin-top: 16px; }

@media (max-width: 720px) {
  .after-sales { padding: 14px 12px 32px; }
  .as-stats { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .as-row { flex-direction: column; gap: 8px; }
  .as-row-side { flex-direction: row; align-items: center; width: 100%; justify-content: space-between; }
  .as-form { grid-template-columns: minmax(0, 1fr); }
  .as-field-wide { grid-column: 1; }
}
</style>
