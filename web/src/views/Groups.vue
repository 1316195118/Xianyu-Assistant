<script setup>
import { ref, reactive, computed, onMounted, onActivated, onBeforeUnmount, watch, nextTick } from 'vue'
import { api } from '../api'
import { confirm } from '../confirm'
import { undoAction } from '../feedback'
import { fmtMoney, shortTime, todayStr, copyText } from '../utils'
import HelpTip from '../components/HelpTip.vue'
import AnimatedNumber from '../components/AnimatedNumber.vue'
import MergeSuggest from '../components/MergeSuggest.vue'

const props = defineProps({
  refreshKey: { type: Number, default: 0 },
  focusGroupId: { type: Number, default: null }
})
const emit = defineEmits(['notify', 'edit', 'view', 'focused', 'goto-settings'])
// profitRateLabel 格式化联单利润率显示文本。
function profitRateLabel(stats) {
  const sales = Number(stats?.sales) || 0
  return sales > 0 ? (Number(stats?.profit_rate) || 0).toFixed(1) + '%' : '—'
}
// profitRateTone 根据利润率正负返回对应视觉色调。
function profitRateTone(stats) {
  const sales = Number(stats?.sales) || 0
  const rate = Number(stats?.profit_rate) || 0
  if (!(sales > 0) || Math.abs(rate) < 0.01) return 'flat'
  return rate > 0 ? 'pos' : 'neg'
}

const groups = ref([])
const loading = ref(false)
const error = ref('')
const editingId = ref(null)
const expectedGroupUpdatedAt = ref('')
const showEditor = ref(false)
const saving = ref(false)
const focusedId = ref(null)   // 从明细联动过来时高亮 + 展开全部关联记录
const expandedId = ref(null)
const mergeOpen = ref(false)
// 联单详情：卡片只留关键数字，其余全在这里看
const detailGroup = ref(null)
const detailLoading = ref(false)
// 列表只拿前几条做预览（?lite=1）：详情需要的完整单据在这里按 id 补拉，
// 否则几百张联单一次性传几 MB，手机端首屏会明显变慢。
async function openDetail(g) {
  detailGroup.value = g
  if (!g.items_truncated) return
  const id = g.id
  detailLoading.value = true
  try {
    const full = await api.group(id)
    if (detailGroup.value && detailGroup.value.id === id) detailGroup.value = full
  } catch (e) {
    emit('notify', e.message || '联单详情加载失败', true)
  } finally {
    detailLoading.value = false
  }
}
// viewRow 打开指定记录进入只读查看流程。
function viewRow(row) {
  if (!row || row.external || !row.item) return
  // 不关联单详情：关单据返回来要落在详情里，而不是被弹回联单列表。
  // 单据浮层用 .is-over-sheet 提到详情之上（见 style.css）。
  emit('view', row.item)
}
// settleFromDetail 对联单执行结算或取消结算。
async function settleFromDetail(g) { await toggleSettle(g); detailGroup.value = null }
// editFromDetail 从详情面板进入联单编辑。
function editFromDetail(g) { detailGroup.value = null; openEdit(g) }
// delFromDetail 从详情面板删除联单。
async function delFromDetail(g) { detailGroup.value = null; await del(g) }

// ---------- 分享：给朋友看的只读清单（挂在联单里，每张联单一条链接） ----------
const shareOpen = ref(false)
const shareLoading = ref(false)
const shareBusy = ref(false)
const shareErr = ref('')
const shareGroup = ref(null) // 正在分享的联单
const shareInfo = ref({ active: false, url: '', expires_at: '', ttl_days: 7 })
// 内网/本机地址的链接朋友打不开，提前点破，别让人发出去才发现。
const shareIsPrivate = computed(() => {
  const u = String(shareInfo.value.url || '')
  return /^https?:\/\/(10\.|127\.|192\.168\.|172\.(1[6-9]|2\d|3[01])\.|localhost|\[::1\])/i.test(u)
})

// openShare 读取并展开指定联单的公开分享链接。
async function openShare(g) {
  shareGroup.value = g
  shareOpen.value = true
  shareErr.value = ''
  shareLoading.value = true
  try {
    shareInfo.value = { active: false, url: '', expires_at: '', ttl_days: 7, ...(await api.groupShare(g.id)) }
  } catch (e) {
    shareErr.value = e.message || '读取分享链接失败'
  } finally {
    shareLoading.value = false
  }
}

// createShare 为联单创建或轮换公开分享令牌。
async function createShare() {
  if (shareBusy.value || !shareGroup.value) return
  shareBusy.value = true
  shareErr.value = ''
  try {
    shareInfo.value = { ...shareInfo.value, ...(await api.createGroupShare(shareGroup.value.id)) }
    emit('notify', '分享链接已生成，7 天内有效')
  } catch (e) {
    shareErr.value = e.message || '生成分享链接失败'
  } finally {
    shareBusy.value = false
  }
}

// stopShare 撤销联单公开分享链接。
async function stopShare() {
  const ok = await confirm({
    title: '停止分享',
    message: '停止后这个链接立刻失效，已经发出去的朋友将打不开。',
    confirmText: '停止分享',
    danger: true
  })
  if (!ok) return
  shareBusy.value = true
  try {
    await api.stopGroupShare(shareGroup.value.id)
    shareInfo.value = { ...shareInfo.value, active: false, url: '' }
    emit('notify', '已停止分享')
  } catch (e) {
    shareErr.value = e.message || '停止分享失败'
  } finally {
    shareBusy.value = false
  }
}

// copyShareLink 将联单公开链接复制到剪贴板。
async function copyShareLink() {
  const ok = await copyText(shareInfo.value.url)
  emit('notify', ok ? '链接已复制' : '复制失败，请长按链接手动复制', !ok)
}

const form = reactive({ title: '', note: '', item_ids: [] })
const editorEl = ref(null)
const q = ref('')
const side = ref('')
const candidates = ref([])
const candidateLoading = ref(false)
const candidateError = ref('')
let candSeq = 0
const selectedMap = ref({})
// 已选记录的商品名（用于推荐标题）。搜索切换候选后，旧的选中项会离开 candidates，
// 所以这里单独留一份 id -> {product, kind}
const pickedInfo = ref({})
let searchTimer = null

let lastLoadedAt = 0
// load 加载当前视图所需的数据并更新页面状态。
async function load() {
  lastLoadedAt = Date.now()
  loading.value = true; error.value = ''
  try { groups.value = (await api.groupsLite()).items || [] }
  catch (e) { error.value = e.message || '加载失败' }
  finally { loading.value = false }
}
onMounted(load)
// 切回本页静默刷新：旧内容先顶上，不闪骨架
onActivated(() => { if (Date.now() - lastLoadedAt > 800) load() })
watch(() => props.refreshKey, load)

// 合并建议：不再一键硬合，先把「标题很像的联单」「同名散单」列成建议，
// 用户挑完、改完标题再提交（面板在 MergeSuggest.vue 里）。
function openMerge() {
  mergeOpen.value = true
}

watch(() => props.focusGroupId, async (id) => {
  if (!id) return
  if (!groups.value.length) await load()
  focusedId.value = id
  expandedId.value = id
  emit('focused')
  // 滚动到该联单卡片
  setTimeout(() => {
    const el = document.querySelector('[data-group-id="' + id + '"]')
    if (el) el.scrollIntoView({ behavior: 'smooth', block: 'center' })
  }, 80)
}, { immediate: true })

const sortedGroups = computed(() => {
  const list = [...groups.value]
  // 默认按净利润从高到低，方便看「什么商品好卖、利润高」
  return list.sort((a, b) => (b.stats?.profit || 0) - (a.stats?.profit || 0))
})

// ---- 分批渲染：保持「按全部联单净利润排序」的语义，只控制一次挂多少个 DOM ----
//
// 联单可能上千张，一次性全部渲染会让首屏卡顿、滚动发涩。
// 这里不改变排序（仍然是全部联单一起排序后的顺序），只做「先渲染前 N 张，
// 滚到底部再追加 N 张」，因此任何一张联单的排名、位置都不会变。
const GROUP_PAGE = 40
const visibleCount = ref(GROUP_PAGE)
const visibleGroups = computed(() => sortedGroups.value.slice(0, visibleCount.value))
const hasMoreGroups = computed(() => visibleCount.value < sortedGroups.value.length)
const sentinel = ref(null)
let groupObserver = null

function showMoreGroups() {
  if (!hasMoreGroups.value) return
  visibleCount.value = Math.min(visibleCount.value + GROUP_PAGE, sortedGroups.value.length)
}

// 数据变化时重置窗口，避免「上一批数据渲染到 200 条」影响新数据的首屏。
watch(() => groups.value.length, () => {
  visibleCount.value = GROUP_PAGE
})

// 聚焦某个联单时，窗口必须扩到能包含它，否则会找不到节点、滚不过去。
watch(() => props.focusGroupId, (id) => {
  if (!id) return
  const idx = sortedGroups.value.findIndex((g) => g.id === id)
  if (idx >= 0 && idx >= visibleCount.value) {
    visibleCount.value = Math.ceil((idx + 1) / GROUP_PAGE) * GROUP_PAGE
  }
})

// 触底自动追加：用 IntersectionObserver 而不是 scroll 监听，
// 后者在长列表里每帧都要读布局，反而更卡。
function setupGroupObserver() {
  if (groupObserver) { groupObserver.disconnect(); groupObserver = null }
  if (!sentinel.value || typeof IntersectionObserver === 'undefined') return
  groupObserver = new IntersectionObserver((entries) => {
    for (const e of entries) {
      if (e.isIntersecting) { showMoreGroups(); break }
    }
  }, { rootMargin: '320px' })
  groupObserver.observe(sentinel.value)
}
onMounted(() => nextTick(setupGroupObserver))
onActivated(() => nextTick(setupGroupObserver))
watch(sentinel, () => nextTick(setupGroupObserver))
onBeforeUnmount(() => { if (groupObserver) groupObserver.disconnect() })

const selectedCount = computed(() => form.item_ids.length)

// rememberItem 按编号缓存成员记录，供联单详情快速读取。
function rememberItem(it) {
  if (!it || !it.id) return
  pickedInfo.value[it.id] = { product: String(it.product || '').trim(), kind: it.kind }
}

// 选完商品自动给一个标题建议，但**不自动填**——由用户决定要不要采用
const suggestedTitle = computed(() => {
  const ids = form.item_ids
  if (!ids.length) return ''
  const names = ids.map(id => (pickedInfo.value[id] || {}).product || '').filter(Boolean)
  if (!names.length) return ''
  const uniq = [...new Set(names)]
  if (uniq.length === 1) return names.length > 1 ? `${uniq[0]} × ${names.length}` : uniq[0]
  const base = uniq[0].length > 16 ? uniq[0].slice(0, 16) + '…' : uniq[0]
  return `${base} 等 ${ids.length} 件`
})
// roleOf 根据记录买卖字段返回买进、卖出或完整记录角色。
const roleOf = (it) => it.kind === 'purchase' ? '买单' : '卖单'
// roleClass 返回记录角色对应的样式类名。
const roleClass = (it) => it.kind === 'purchase' ? 'badge-buy' : 'badge-sell'

// 联单卡片里的展示行：真实明细 + 本联单自己的外部成交。
// 外面包一层统一结构，模板只认字段，不用在两处判断数据来自哪张表。
function groupRows(g) {
  const rows = (g.items || []).map(it => ({
    key: 'i' + it.id,
    product: it.product,
    kindLabel: roleOf(it),
    kindClass: roleClass(it),
    amount: it.has_sell ? (it.sell_price || it.sell_net) : (it.buy_price || it.unit_cost),
    muted: !it.has_sell && !(it.buy_price || it.unit_cost),
    external: false,
    item: it,                  // 点击这一行直接打开这条记录的详情
    source: it.source || '',
    // 各自的金额总览：口径与联单合计一致。卖单给卖出价/手续费/运费/到手价，
    // 买单给买进价/运费；外部单只有一笔金额，不给明细。
    nums: it.has_sell
      ? [
          { label: '卖出价', v: it.sell_price, main: false },
          { label: '手续费', v: (Number(it.sell_fee) || 0) + (Number(it.sell_wuyou_fee) || 0), main: false },
          { label: '运费', v: it.sell_shipping, main: false },
          { label: '到手价', v: it.sell_net || Math.round(((it.sell_price || 0) - (Number(it.sell_fee) || 0) - (Number(it.sell_wuyou_fee) || 0) - (it.sell_shipping || 0)) * 100) / 100, main: true }
        ]
      : (it.has_buy
        ? [
            { label: '买进价', v: it.buy_price, main: false },
            { label: '运费', v: it.buy_shipping, main: false }
          ]
        : null)
  }))
  for (const e of [...(g.externals || []), ...(g.externals_buy || [])]) {
    rows.push({
      key: 'e' + e.id,
      product: e.product,
      kindLabel: e.kind === 'buy' ? '买单' : '卖单',
      kindClass: 'badge-ext',
      amount: e.amount,
      muted: false,
      external: true,
      item: null,
      source: e.source || ''
    })
  }
  return rows
}

// 联单的货物来源：取联单内「买进侧」的来源。全是同一个就显示它，
// 混着不同来源时显示「多来源」，一个都没标则什么都不显示。
function groupSource(g) {
  const set = new Set()
  for (const it of (g.items || [])) {
    if (it.has_buy && it.source) set.add(it.source)
  }
  for (const e of (g.externals_buy || [])) {
    if (e.source) set.add(e.source)
  }
  if (set.size === 0) return ''
  if (set.size === 1) return [...set][0]
  return '多来源'
}
// 对方昵称：买单看卖家、卖单看买家（与明细列表保持一致）
const counterpartyOf = (it) => String((it.has_sell ? it.sell_counterparty : it.buy_counterparty) || '').trim()

// openCreate 初始化并打开新建联单编辑器。
function openCreate() {
  editingId.value = null
  expectedGroupUpdatedAt.value = ''
  form.title = ''; form.note = ''; form.item_ids = []
  q.value = ''; side.value = ''; selectedMap.value = {}; pickedInfo.value = {}
  externals.value = []
  externalsBuy.value = []
  extDirty.value = { sell: false, buy: false }
  showEditor.value = true
  loadCandidates()
  scrollToEditor()
}
// 编辑器是页面顶部的一块卡片：打开后必须自己滚过去，
// 否则点了「编辑」看着像什么都没发生（联单列表在下面，视口停在原处）。
async function scrollToEditor() {
  await nextTick()
  const el = editorEl.value
  if (!el) return
  // 顶栏是 sticky 的，scrollIntoView 会把标题顶到栏下面，这里留出 84px
  const y = el.getBoundingClientRect().top + window.scrollY - 84
  window.scrollTo({ top: Math.max(y, 0), behavior: 'smooth' })
}
// openEdit 载入联单成员和外部成交并打开编辑器。
async function openEdit(g) {
  if (blockIfSettled(g, '修改')) return
  // 列表是瘦身数据：编辑要基于完整单据，先按 id 补拉（拿不到就退回当前数据）
  if (g.items_truncated) {
    try { g = await api.group(g.id) } catch (e) { emit('notify', e.message || '联单数据加载失败', true); return }
  }
  editingId.value = g.id
  expectedGroupUpdatedAt.value = g.updated_at || ''
  form.title = g.title; form.note = g.note || ''
  // 外部成交单独一块维护：它们只活在这个联单里，不占候选、不进明细
  applyExternals(g.externals)
  extDirty.value = { sell: false, buy: false }
  form.item_ids = [...(g.item_ids || [])]
  selectedMap.value = {}
  pickedInfo.value = {}
  form.item_ids.forEach(id => { selectedMap.value[id] = true })
  for (const it of (g.items || [])) rememberItem(it)
  q.value = ''; side.value = ''
  showEditor.value = true
  scrollToEditor()
  await loadCandidates()
  // 已选记录保证出现在候选列表里（即使不在最近 60 条）
  for (const it of (g.items || [])) {
    if (!candidates.value.some(c => c.item.id === it.id)) {
      candidates.value.unshift({ item: it, score: 100, reason: '已选' })
    }
  }
}
// closeEditor 在无未保存修改或用户确认后关闭联单编辑器。
async function closeEditor() {
  if (extDirty.value.sell || extDirty.value.buy) {
    const ok = await confirm({
      title: '外部成交还没保存',
      message: '现在收起会丢掉刚填的外部买入 / 卖出。',
      detail: ['每块右上角都有独立的「保存」按钮，点一下就会写进这张联单。'],
      confirmText: '丢弃并收起', danger: true
    })
    if (!ok) return
  }
  showEditor.value = false
}

// ---------- 外部成交（线下 / 其他平台，没有闲鱼订单号） ----------
// 只存在这个联单里：不写明细、不进全局统计，只在本联单的销售额 / 货品成本里生效。
// 买入和卖出对称，两边都单独记一笔，并在卡片上用「外部」标签区分。
const externals = ref([])     // 外部卖出
const externalsBuy = ref([])  // 外部买入

const extSaving = ref('')
const extDirty = ref({ sell: false, buy: false })

// extList 返回编辑器当前类型的外部成交列表。
const extList = (key) => (key === 'buy' ? externalsBuy.value : externals.value)
// mapExternal 将服务端外部成交字段映射为编辑器表单。
const mapExternal = (e) => ({
  id: e.id,
  product: e.product || '',
  amount: e.amount || 0,
  quantity: e.quantity || 1,
  counterparty: e.counterparty || '',
  time: String(e.time || '').slice(0, 10),
  note: e.note || ''
})
// applyExternals 将表单中的外部成交写回编辑器状态。
function applyExternals(list) {
  externals.value = (list || []).filter(e => e.kind !== 'buy').map(mapExternal)
  externalsBuy.value = (list || []).filter(e => e.kind === 'buy').map(mapExternal)
}
// 分块保存回包只同步「刚保存的这一块」：另一块可能还有没提交的编辑，
// 整包覆盖会把用户刚敲进去的内容悄悄抹掉。
function applyExternalBlock(list, key) {
  const isBuy = key === 'buy'
  const next = (list || []).filter(e => (e.kind === 'buy') === isBuy).map(mapExternal)
  if (isBuy) externalsBuy.value = next
  else externals.value = next
}
// markExtDirty 标记某类外部成交存在未保存修改。
function markExtDirty(key) { extDirty.value[key === 'buy' ? 'buy' : 'sell'] = true }
// addExternal 追加一条空白外部买入或卖出。
function addExternal(key) {
  extList(key).push({
    id: 0, product: '', amount: null, quantity: 1,
    counterparty: '', time: todayStr(), note: '', source: ''
  })
  markExtDirty(key)
}
// removeExternal 删除指定外部成交并标记待保存。
function removeExternal(key, i) { extList(key).splice(i, 1); markExtDirty(key) }

// 每块自己的「保存」：只替换这一块，不碰标题、不碰成员、也不碰另一块。
// 联单还没创建时，先按当前标题 + 已选记录建一张，再把两块一起存进去。
async function saveExtBlock(key) {
  // 和整单保存共用一把写锁：两条路径都会 createGroup，同时点会建出两张联单
  if (saving.value || extSaving.value) return
  const kind = key === 'buy' ? 'buy' : 'sell'
  const e = externalError()
  if (e) { emit('notify', e, true); return }
  if (selectedCount.value === 0 && !normExternals(externals.value).length && !normExternals(externalsBuy.value).length) {
    emit('notify', '先勾选至少一条记录，或填一笔外部成交', true); return
  }
  if (!form.title.trim()) {
    emit('notify', '先填写联单标题，才能单独保存外部成交', true); return
  }
  extSaving.value = key
  try {
    if (!editingId.value) {
      const g = await api.createGroup({
        title: form.title.trim(), note: form.note.trim(), item_ids: form.item_ids,
        externals: normExternals(externals.value), externals_buy: normExternals(externalsBuy.value)
      })
      editingId.value = g.id
      expectedGroupUpdatedAt.value = g.updated_at || ''
      applyExternals(g.externals)
      extDirty.value = { sell: false, buy: false }
      emit('notify', '联单已创建，外部成交已保存')
      load()
      return
    }
    const g = await api.saveGroupExternals(editingId.value, kind, normExternals(extList(key)), expectedGroupUpdatedAt.value)
    expectedGroupUpdatedAt.value = g.updated_at || ''
    applyExternalBlock(g.externals, kind)
    extDirty.value[kind === 'buy' ? 'buy' : 'sell'] = false
    emit('notify', kind === 'buy' ? '外部买入已保存' : '外部卖出已保存')
    load()
  } catch (err) {
    if (await handleGroupConflict(err)) return
    emit('notify', err.message || '保存失败', true)
  } finally {
    extSaving.value = ''
  }
}
// 合计只做展示：金额本身就是这一单的总价，数量不参与乘算
const extTotal = (list) => Math.round(list.reduce((s, e) => s + (Number(e.amount) || 0), 0) * 100) / 100

const extBlocks = computed(() => [
  {
    key: 'sell',
    title: '外部卖出',
    hint: '不在闲鱼成交的单；只进这个联单的销售额，不写进明细',
    amountLabel: '卖出金额', partyLabel: '买家 / 渠道', dateLabel: '成交日期',
    empty: '整批货线下卖掉了、闲鱼上没有记录？点「添加一笔」补进来。',
    tip: '金额按整单总价填，数量只作记录',
    items: externals.value,
    total: extTotal(externals.value)
  },
  {
    key: 'buy',
    title: '外部买入',
    hint: '没走闲鱼的进货；只进这个联单的货品成本，不写进明细',
    amountLabel: '买进金额', partyLabel: '卖家 / 渠道', dateLabel: '买进日期',
    empty: '线下收的货、没有闲鱼订单？点「添加一笔」把它记成成本。',
    tip: '金额按整单总价填，数量只作记录',
    items: externalsBuy.value,
    total: extTotal(externalsBuy.value)
  }
])

// normExternals 清理外部成交空行、金额和文本后供提交。
function normExternals(list) {
  return list
    .filter(e => String(e.product || '').trim() || Number(e.amount) > 0)
    .map(e => ({
      id: e.id || 0,
      product: String(e.product || '').trim(),
      amount: Math.round((Number(e.amount) || 0) * 100) / 100,
      quantity: Math.max(1, parseInt(e.quantity) || 1),
      counterparty: String(e.counterparty || '').trim(),
      time: String(e.time || '').slice(0, 10),
      note: String(e.note || '').trim(),
      source: String(e.source || '')
    }))
}
// externalError 返回外部成交表单第一条校验错误。
function externalError() {
  for (const b of extBlocks.value) {
    for (const e of b.items) {
      const hasSomething = String(e.product || '').trim() || Number(e.amount) > 0
      if (!hasSomething) continue
      if (!String(e.product || '').trim()) return b.title + '要填商品 / 说明'
      if (!(Number(e.amount) > 0)) return `${b.title}「${e.product}」的金额要大于 0`
    }
  }
  return ''
}

// loadCandidates 按当前搜索条件读取可加入联单的记录。
async function loadCandidates() {
  // 搜索是防抖触发的，先发的请求可能后到；只认最后一次，避免旧候选盖掉新结果
  const seq = ++candSeq
  candidateLoading.value = true
  candidateError.value = ''
  try {
    const p = { side: side.value }
    if (q.value.trim()) p.q = q.value.trim()
    else if (form.title.trim()) p.similar = form.title.trim()
    const r = await api.groupCandidates(p)
    if (seq !== candSeq) return
    candidates.value = r.items || []
  } catch (e) {
    if (seq !== candSeq) return
    // 失败不能装成「没有候选」——那会让人以为真的没数据，进而手动重选一遍
    candidates.value = []
    candidateError.value = e.message || '候选加载失败'
  } finally {
    if (seq === candSeq) candidateLoading.value = false
  }
}
// onSearchInput 防抖刷新联单候选搜索。
function onSearchInput() { clearTimeout(searchTimer); searchTimer = setTimeout(loadCandidates, 300) }
// onTitleInput 将标题修改标记为未保存状态。
function onTitleInput() { if (!q.value.trim()) { clearTimeout(searchTimer); searchTimer = setTimeout(loadCandidates, 400) } }
// toggleSelect 切换一条候选记录是否加入联单。
function toggleSelect(id) {
  const i = form.item_ids.indexOf(id)
  if (i >= 0) { form.item_ids.splice(i, 1); selectedMap.value[id] = false }
  else {
    form.item_ids.push(id); selectedMap.value[id] = true
    const c = candidates.value.find(x => x.item.id === id)
    if (c) rememberItem(c.item)
  }
}
// autoMatch 自动选择同名买卖记录组成联单候选。
function autoMatch() {
  // 一键把同名 / 高相似候选加入（相似度 ≥ 80）
  let n = 0
  for (const c of candidates.value) {
    if (c.score >= 80 && !selectedMap.value[c.item.id]) {
      toggleSelect(c.item.id); n++
    }
  }
  emit('notify', n ? `已自动匹配 ${n} 条同名/高相似记录` : '没有找到高相似记录，请手动搜索选择')
}
// save 保存当前编辑内容并处理失败状态。
async function save() {
  if (saving.value || extSaving.value) return
  if (!form.title.trim()) { emit('notify', '请填写联单标题', true); return }
  const extErr = externalError()
  if (extErr) { emit('notify', extErr, true); return }
  const exts = normExternals(externals.value)
  const extBuys = normExternals(externalsBuy.value)
  // 只有外部成交也能成单：整批货线下买进、线下卖掉、闲鱼一条记录都没有的情况是存在的
  if (!selectedCount.value && !exts.length && !extBuys.length) {
    emit('notify', '请至少勾选一条买单或卖单，或补一笔外部成交', true); return
  }
  saving.value = true
  try {
    const payload = {
      title: form.title.trim(), note: form.note.trim(),
      item_ids: form.item_ids, externals: exts, externals_buy: extBuys
    }
    if (editingId.value) {
      payload.expected_updated_at = expectedGroupUpdatedAt.value
      const g = await api.updateGroup(editingId.value, payload)
      expectedGroupUpdatedAt.value = g.updated_at || ''
      editingId.value = g.id || editingId.value
    }
    else await api.createGroup(payload)
    emit('notify', editingId.value ? '联单已更新' : '联单已创建')
    closeEditor(); load()
  } catch (e) {
    if (await handleGroupConflict(e)) return
    emit('notify', e.message || '保存失败', true)
  }
  finally { saving.value = false }
}

// handleGroupConflict 收到乐观锁冲突后载入最新联单并提示用户复核。
async function handleGroupConflict(err) {
  if (err?.status !== 409 || err?.data?.code !== 'conflict') return false
  const ok = await confirm({
    title: '这张联单刚被别人改过',
    message: err.message || '继续保存会覆盖对方刚写的内容。',
    detail: ['重新载入后会保留对方的最新标题、成员和外部成交。', '请核对差异后再保存你的修改。'],
    confirmText: '载入最新内容'
  })
  if (ok) {
    const latest = err.data?.current || (editingId.value ? await api.group(editingId.value).catch(() => null) : null)
    await load()
    if (latest) await openEdit(latest)
  }
  return true
}
// del 删除当前选中的数据。
async function del(g) {
  if (blockIfSettled(g, '删除')) return
  const ok = await confirm({
    title: '删除联单？',
    message: `「${g.title}」将被移除。`,
    detail: '只删除联单分组，不会删除其中的买卖记录。',
    confirmText: '删除联单', danger: true
  })
  if (!ok) return
  try {
    const res = await api.removeGroup(g.id)
    emit('notify', '联单已删除', false, undoAction(res.undo_token, {
      after: load,
      notify: (t) => emit('notify', t),
      doneText: '已撤销删除'
    }))
    load()
  } catch (e) { emit('notify', '删除失败：' + e.message, true) }
}
// isSettled 判断联单是否已经结算。
const isSettled = (g) => !!g.settled_at
const heroStats = computed(() => {
  let settled = 0
  for (const g of groups.value) if (g.settled_at) settled++
  return { total: groups.value.length, open: groups.value.length - settled, settled }
})
// 已完结联单是已对过账的快照：只能先「重新开启」，再改标题或增减成员
function blockIfSettled(g, action = '修改') {
  if (!isSettled(g)) return false
  emit('notify', `「${g.title || '未命名联单'}」已完结，${action}前请先点「重新开启」`, true)
  return true
}
// 印章上的完结日期：2026-11-14 12:00:00 -> 2026.11.14
const stampDate = (s) => {
  const d = String(s || '').replace('T', ' ').slice(0, 10).replace(/-/g, '.')
  return d || '已结清'
}
// toggleSettle 按当前状态标记或取消联单结算。
async function toggleSettle(g) {
  try {
    const r = await api.settleGroup(g.id, !isSettled(g))
    if (r.ok) {
      emit('notify', r.settled ? '联单已完结并锁定对账' : '已重新开启联单')
      load()
    }
  } catch (e) { emit('notify', '操作失败：' + e.message, true) }
}
</script>

<template>
  <div class="page">
    <div v-if="error" class="alert-err">{{ error }} <button class="btn btn-sm" @click="load">重试</button></div>

    <section class="card groups-hero" aria-labelledby="groups-hero-title">
      <div class="gh-main">
        <span class="gh-icon" aria-hidden="true">
          <svg width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round">
            <path d="M10 13a5 5 0 0 0 7.1.1l2.1-2.1a5 5 0 0 0-7.1-7.1L11 5"/>
            <path d="M14 11a5 5 0 0 0-7.1-.1l-2.1 2.1A5 5 0 0 0 11.9 20l1.1-1.1"/>
          </svg>
        </span>
        <div class="gh-copy">
          <span class="gh-eyebrow"><span>联单核算</span><i aria-hidden="true"></i><span>按批汇总</span></span>
          <div class="gh-title-row">
            <h2 id="groups-hero-title">每批货，赚了多少一眼看清</h2>
            <HelpTip text="把同一批货的多个买单 / 卖单挂到一个联单，自动汇总净利润、利润率、服务费与运费" />
          </div>
          <p>把同批买卖记录归入一张联单，销售额、成本、在库占用和最终利润自动汇总。</p>
        </div>
      </div>
      <div class="gh-side">
        <div class="gh-metrics" aria-label="联单概览">
          <div class="gh-metric"><span>全部联单</span><b>{{ heroStats.total }}</b></div>
          <div class="gh-metric is-open"><span>进行中</span><b>{{ heroStats.open }}</b></div>
          <div class="gh-metric is-done"><span>已完结</span><b>{{ heroStats.settled }}</b></div>
        </div>
        <div class="hero-actions">
          <button class="btn btn-primary" @click="openCreate"><svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round"><line x1="12" y1="5" x2="12" y2="19"/><line x1="5" y1="12" x2="19" y2="12"/></svg>新建联单</button>
          <button class="btn btn-ghost" @click="openMerge">
            <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><path d="M8 3H5a2 2 0 0 0-2 2v3"/><path d="M16 3h3a2 2 0 0 1 2 2v3"/><path d="M8 21H5a2 2 0 0 1-2-2v-3"/><path d="M16 21h3a2 2 0 0 0 2-2v-3"/><path d="M8 12h8"/></svg>
            合并建议
          </button>
        </div>
      </div>
    </section>

    <!-- 编辑器 -->
    <section v-if="showEditor" ref="editorEl" class="card editor-card">
      <div class="panel-head"><h3>{{ editingId ? '编辑联单' : '新建联单' }}</h3><button class="btn btn-sm btn-ghost" @click="closeEditor">收起</button></div>
      <div class="editor-grid">
        <div class="field">
          <label>联单标题 <span class="req">*</span><HelpTip text="例如：MikroTik RB5009 这批货" /></label>
          <input class="input" v-model="form.title" @input="onTitleInput" placeholder="输入标题，自动推荐相似商品" />
          <!-- 选完商品后给一个建议标题，用户自己决定要不要用 -->
          <div v-if="suggestedTitle && suggestedTitle !== form.title.trim()" class="title-suggest">
            <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 3l1.9 4.6L18.5 9.5l-4.6 1.9L12 16l-1.9-4.6L5.5 9.5l4.6-1.9L12 3z"/></svg>
            <span class="ts-label">建议标题</span>
            <b class="ts-text">{{ suggestedTitle }}</b>
            <button class="btn btn-sm btn-quiet" @click="form.title = suggestedTitle">采用</button>
          </div>
        </div>
        <div class="field">
          <label>备注</label>
          <input class="input" v-model="form.note" placeholder="选填，记录这批货的说明" />
        </div>
      </div>

      <!-- 外部卖出：线下 / 其他平台 / 熟人买走的货，没有闲鱼订单号，但一样是一笔成交。
           只存在这个联单自己的表里：不进明细、不影响全局统计，联单删掉时一起消失。 -->
      <div v-for="b in extBlocks" :key="b.key" class="ext-box">
        <div class="ext-head">
          <div class="ext-title">
            <b>{{ b.title }}<span v-if="extDirty[b.key]" class="ext-dirty">未保存</span></b>
            <HelpTip :text="b.hint" />
          </div>
          <button v-if="b.items.length" class="btn btn-sm"
                  :class="extDirty[b.key] ? 'btn-primary' : 'btn-ghost'"
                  :disabled="!!extSaving || saving" @click="saveExtBlock(b.key)"
                  :title="editingId ? '只保存这一块，不影响标题和其他内容' : '会先按当前标题创建联单，再保存'">
            {{ extSaving === b.key ? '保存中…' : (extDirty[b.key] ? '保存' : '已保存') }}
          </button>
          <button class="btn btn-sm btn-ghost" @click="addExternal(b.key)">
            <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round"><line x1="12" y1="5" x2="12" y2="19"/><line x1="5" y1="12" x2="19" y2="12"/></svg>
            添加一笔
          </button>
        </div>
        <div v-if="b.items.length" class="ext-list">
          <!-- 每笔都按「录入商品」那套字段式布局：一行两列、有字段名，填的时候不用猜哪格填什么 -->
          <div v-for="(e, i) in b.items" :key="e.id || (b.key + i)" class="ext-card">
            <div class="ext-card-head">
              <span class="ext-card-idx">第 {{ i + 1 }} 笔</span>
              <button class="icon-btn icon-btn-danger" @click="removeExternal(b.key, i)" :title="'移除这笔' + b.title" :aria-label="'移除这笔' + b.title">
                <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round"><line x1="6" y1="6" x2="18" y2="18"/><line x1="18" y1="6" x2="6" y2="18"/></svg>
              </button>
            </div>
            <div class="form-grid tight">
              <div class="field full">
                <label>商品 / 说明</label>
                <input class="input" v-model="e.product" placeholder="卖了什么 / 买了什么" @input="markExtDirty(b.key)" />
              </div>
              <div class="field">
                <label>{{ b.amountLabel }}</label>
                <input class="input num" type="number" min="0" step="0.01" v-model.number="e.amount" placeholder="0.00" @input="markExtDirty(b.key)" />
              </div>
              <div class="field">
                <label>数量</label>
                <input class="input num" type="number" min="1" step="1" v-model.number="e.quantity" @input="markExtDirty(b.key)" />
              </div>
              <div class="field">
                <label>{{ b.partyLabel }}</label>
                <input class="input" v-model="e.counterparty" placeholder="选填" @input="markExtDirty(b.key)" />
              </div>
              <div class="field">
                <label>{{ b.dateLabel }}</label>
                <input class="input" type="date" v-model="e.time" @change="markExtDirty(b.key)" />
              </div>
              <div class="field">
                <label>货物来源</label>
                <select class="select" v-model="e.source" @change="markExtDirty(b.key)">
                  <option value="">未标注</option>
                  <option value="自采">自采</option>
                  <option value="回收">回收</option>
                  <option value="寄卖">寄卖</option>
                  <option value="闲鱼">闲鱼</option>
                </select>
              </div>
              <div class="field">
                <label>备注</label>
                <input class="input" v-model="e.note" placeholder="选填" @input="markExtDirty(b.key)" />
              </div>
            </div>
          </div>
          <div class="ext-foot muted">
            合计 <b class="num">{{ fmtMoney(b.total) }}</b> · 共 {{ b.items.length }} 笔
            <span class="ext-tip">{{ b.tip }}</span>
          </div>
        </div>
        <div v-else class="ext-empty muted">{{ b.empty }}</div>
      </div>

      <div class="cand-toolbar">
        <div class="search-wrap">
          <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round"><circle cx="11" cy="11" r="7"/><line x1="21" y1="21" x2="16.65" y2="16.65"/></svg>
          <input class="input" v-model="q" @input="onSearchInput" placeholder="搜索商品 / 订单号 / 昵称；留空则按标题推荐相似" />
        </div>
        <select class="select" v-model="side" @change="loadCandidates">
          <option value="">买 + 卖</option><option value="buy">只看买单</option><option value="sell">只看卖单</option>
        </select>
        <button class="btn btn-sm" @click="autoMatch">一键匹配相似</button>
        <button class="btn btn-sm btn-ghost" @click="loadCandidates">刷新</button>
      </div>

      <div class="cand-meta muted">已选 <b>{{ selectedCount }}</b> 条 · 候选 {{ candidates.length }} 条 <span v-if="candidateLoading">· 加载中…</span>（可多选）</div>
      <div v-if="candidateError" class="tip err cand-err" role="alert">
        <span>候选记录没加载出来：{{ candidateError }}</span>
        <button class="btn btn-sm" @click="loadCandidates">重试</button>
      </div>
      <div class="cand-list">
        <label v-for="c in candidates" :key="c.item.id" class="cand-item" :class="{ on: selectedMap[c.item.id] }">
          <input type="checkbox" :checked="!!selectedMap[c.item.id]" @change="toggleSelect(c.item.id)" />
          <span class="badge mini" :class="roleClass(c.item)">{{ roleOf(c.item) }}</span>
          <div class="cand-main">
            <div class="cand-title">{{ c.item.product || '未命名商品' }}</div>
            <!-- 候选只显示这条单据真正有的那一侧金额：买单不列卖出价、卖单不列买进价；
                 利润在挑选阶段没有意义（卖单的"利润"还没扣货品成本，买单的利润本来就是 0） -->
            <div class="cand-sub muted">
              <span>{{ shortTime(c.item.deal_time) }}</span>
              <template v-if="c.item.has_buy"><span> · 买 {{ fmtMoney(c.item.buy_price) }}</span></template>
              <template v-if="c.item.has_sell"><span> · 卖 {{ fmtMoney(c.item.sell_price) }}</span></template>
              <span v-if="counterpartyOf(c.item)"> · {{ counterpartyOf(c.item) }}</span>
            </div>
          </div>
          <span class="cand-score muted">{{ c.reason }}</span>
        </label>
        <div v-if="!candidates.length && !candidateLoading && !candidateError" class="empty empty-compact">
          <div class="empty-badge"><svg width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><circle cx="11" cy="11" r="7"/><line x1="21" y1="21" x2="16.65" y2="16.65"/></svg></div>
          <div class="empty-title">没有候选记录</div>
          <div class="empty-sub">换个关键词，或先去录入截图</div>
        </div>
      </div>

      <div class="editor-foot">
        <button class="btn btn-quiet" @click="closeEditor">取消</button>
        <button class="btn btn-primary" :disabled="saving || !!extSaving" @click="save">{{ saving ? '保存中…' : (editingId ? '保存修改' : '创建联单') }}</button>
      </div>
    </section>

    <!-- 联单列表：按全部联单净利润排序后分批渲染，滚动到底自动追加 -->
    <div v-if="sortedGroups.length" class="group-grid">
      <section v-for="g in visibleGroups" :key="g.id" class="card group-card"
               :class="{ focused: focusedId === g.id, settled: isSettled(g) }"
               :data-group-id="g.id" @click="openDetail(g)">
        <div class="gc-head">
          <button type="button" class="gc-title gc-open" :title="'查看联单：' + g.title"
                  @click.stop="openDetail(g)">
            <span class="gc-title-mark" aria-hidden="true">
              <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round">
                <path d="M10 13a5 5 0 0 0 7.1.1l2.1-2.1a5 5 0 0 0-7.1-7.1L11 5"/>
                <path d="M14 11a5 5 0 0 0-7.1-.1l-2.1 2.1A5 5 0 0 0 11.9 20l1.1-1.1"/>
              </svg>
            </span>
            <span class="gc-title-copy">
              <span class="gc-title-eyebrow">
                <span class="gc-title-kind">联单</span>
                <span v-if="groupSource(g)" class="src-tag" :class="'src-' + groupSource(g)">{{ groupSource(g) }}</span>
              </span>
              <span class="gc-title-text">{{ g.title || '未命名联单' }}</span>
            </span>
            <span class="gc-title-arrow" aria-hidden="true">
              <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round">
                <path d="m9 18 6-6-6-6"/>
              </svg>
            </span>
          </button>
        </div>

        <div class="gc-line">
          <b class="gc-profit num" :class="(g.stats.profit || 0) >= 0 ? 'pos' : 'neg'">{{ fmtMoney(g.stats.profit || 0) }}</b>
          <span class="gc-sub">净利润<span class="gc-margin" :class="profitRateTone(g.stats)">利润率 {{ profitRateLabel(g.stats) }}</span></span>
        </div>

        <div class="gc-facts">
          <div><span>销售额</span><b class="num">{{ fmtMoney(g.stats.sales) }}</b></div>
          <div><span>货品成本</span><b class="num">{{ fmtMoney(g.stats.goods) }}</b></div>
          <div><span>在库占用</span><b class="num">{{ fmtMoney(g.stats.unsold_cost) }}</b></div>
        </div>

        <div class="gc-foot">
          <span class="gc-left">
            <span class="gc-state" :class="isSettled(g) ? 'done' : 'open'">{{ isSettled(g) ? '已完结' : '进行中' }}</span>
            <span class="gc-count">{{ g.stats.buy_count }} 买 · {{ g.stats.sell_count }} 卖<span v-if="g.note" class="gc-note-dot" title="有备注">备注</span></span>
          </span>
          <!-- 和明细统一为等宽带边框的文字按钮；手机端提高触控高度。 -->
          <div class="gc-mini-acts" @click.stop>
            <button class="btn btn-sm btn-ghost" :title="isSettled(g) ? '重新开启这个联单' : '把这一批货标记为完结'" @click="toggleSettle(g)">
              {{ isSettled(g) ? '开启' : '完结' }}
            </button>
            <button class="btn btn-sm btn-ghost" :class="{ 'is-locked': isSettled(g) }" aria-label="编辑联单"
                    :title="isSettled(g) ? '已完结联单，点一下会提示怎么开' : '编辑'" @click="openEdit(g)">编辑</button>
            <button class="btn btn-sm btn-ghost btn-danger" :class="{ 'is-locked': isSettled(g) }" aria-label="删除联单"
                    :title="isSettled(g) ? '已完结联单，点一下会提示怎么开' : '删除'" @click="del(g)">删除</button>
          </div>
        </div>
      </section>
      <!-- 触底哨兵：滚到这里就再追加一批，不改变任何联单的排序位置 -->
      <div v-if="hasMoreGroups" ref="sentinel" class="gc-more gc-more-row">
        <button type="button" class="btn btn-ghost btn-sm" @click="showMoreGroups">
          显示更多联单（还有 {{ sortedGroups.length - visibleCount }} 个）
        </button>
      </div>
    </div>
    <div v-else-if="!loading" class="card empty">
      <div class="empty-badge"><svg width="26" height="26" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M10 13a5 5 0 0 0 7.5.5l3-3a5 5 0 0 0-7-7l-1.7 1.7"/><path d="M14 11a5 5 0 0 0-7.5-.5l-3 3a5 5 0 0 0 7 7l1.7-1.7"/></svg></div>
      <div class="empty-title">还没有联动单</div>
      <div class="empty-sub">把同一批货的买单和卖单挂在一起，就能看到这批货到底赚了多少</div>
      <button class="btn btn-primary" @click="openCreate">创建第一个联单</button>
    </div>
    <div v-else class="group-grid">
      <div v-for="i in 4" :key="i" class="card skel-card">
        <span class="skeleton skel-line w70"></span>
        <span class="skeleton skel-value"></span>
        <div class="skel-metrics"><span class="skeleton"></span><span class="skeleton"></span><span class="skeleton"></span><span class="skeleton"></span></div>
      </div>
    </div>

    <!-- 联单详情：卡片上放不下的六项金额、备注、全部单据都在这里 -->
    <Teleport to="body">
      <div v-if="detailGroup" class="gd-mask" @click.self="detailGroup = null">
        <div class="gd-panel" role="dialog" aria-modal="true">
          <div class="gd-head">
            <span class="gc-state" :class="isSettled(detailGroup) ? 'done' : 'open'">{{ isSettled(detailGroup) ? '已完结' : '进行中' }}</span>
            <span class="gd-title-block">
              <span class="gd-title-kicker">联单详情</span>
              <span class="gd-title" :title="detailGroup.title">{{ detailGroup.title }}</span>
            </span>
            <button class="icon-btn" aria-label="关闭" @click="detailGroup = null">
              <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round"><path d="M6 6l12 12M18 6L6 18"/></svg>
            </button>
          </div>
          <div class="gd-body">
            <div v-if="detailLoading" class="gd-loading-row"><span class="spin"></span>正在载入单据…</div>
            <div class="gd-profit" :class="(detailGroup.stats.profit || 0) >= 0 ? 'pos' : 'neg'">
              <b class="num">{{ fmtMoney(detailGroup.stats.profit || 0) }}</b>
              <span>净利润 · <em class="gc-margin" :class="profitRateTone(detailGroup.stats)">利润率 {{ profitRateLabel(detailGroup.stats) }}</em></span>
            </div>
            <div class="gc-metrics">
              <div><span>销售额</span><b class="num">{{ fmtMoney(detailGroup.stats.sales) }}</b></div>
              <div><span>货品成本</span><b class="num">{{ fmtMoney(detailGroup.stats.goods) }}</b></div>
              <div><span>运费</span><b class="num">{{ fmtMoney(detailGroup.stats.shipping) }}</b></div>
              <div><span>软件服务费</span><b class="num">{{ fmtMoney((detailGroup.stats.fee || 0) - (detailGroup.stats.wuyou_fee || 0)) }}</b></div>
              <div><span>无忧卖</span><b class="num">{{ fmtMoney(detailGroup.stats.wuyou_fee) }}</b></div>
              <div><span>在库占用</span><b class="num">{{ fmtMoney(detailGroup.stats.unsold_cost) }}</b></div>
            </div>
            <div v-if="detailGroup.note" class="gd-note">{{ detailGroup.note }}</div>
            <div class="gd-sub-title">联单里的单据 <span class="muted">{{ groupRows(detailGroup).length }} 笔</span></div>
            <div class="gc-items gd-rows">
              <button v-for="row in groupRows(detailGroup)" :key="row.key" type="button"
                      class="gc-item" :class="{ 'is-sealed': isSettled(detailGroup), 'gc-item-ext': row.external, 'is-clickable': !row.external }"
                      :disabled="row.external" @click="viewRow(row)"
                      :title="row.external ? '只存在于本联单，不计入明细' : '点击查看这笔订单的详情'">
                <span class="badge mini" :class="row.kindClass">{{ row.kindLabel }}</span>
                <span v-if="row.source" class="src-dot" :class="'src-' + row.source">{{ row.source }}</span>
                <span class="cell-ellipsis" :title="row.product">{{ row.product || '未命名' }}</span>
                <b class="num" :class="{ muted: row.muted }">{{ fmtMoney(row.amount) }}</b>
                <span v-if="row.nums" class="gc-item-nums">
                  <span v-for="n in row.nums" :key="n.label">
                    <i>{{ n.label }}</i><b :class="{ 'is-net': n.main }">{{ fmtMoney(n.v || 0) }}</b>
                  </span>
                </span>
              </button>
            </div>
          </div>
          <div class="gd-foot">
            <button class="btn btn-sm" @click="openShare(detailGroup)">
              <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><circle cx="18" cy="5" r="3"/><circle cx="6" cy="12" r="3"/><circle cx="18" cy="19" r="3"/><path d="M8.6 13.5l6.8 4M15.4 6.5l-6.8 4"/></svg>
              分享给朋友
            </button>
            <button v-if="!isSettled(detailGroup)" class="btn btn-sm btn-danger" @click="delFromDetail(detailGroup)">删除</button>
            <button v-if="!isSettled(detailGroup)" class="btn btn-sm" @click="editFromDetail(detailGroup)">编辑</button>
            <button class="btn btn-sm btn-primary" @click="settleFromDetail(detailGroup)">
              {{ isSettled(detailGroup) ? '重新开启' : '标记完结' }}
            </button>
          </div>
        </div>
      </div>
    </Teleport>

    <!-- 合并建议面板：挑完、改完标题再提交 -->
    <MergeSuggest v-if="mergeOpen" @close="mergeOpen = false" @done="load"
                  @notify="(m, e) => emit('notify', m, e)" />

    <!-- 分享链接：只读清单，免登录，7 天有效 -->
    <Teleport to="body">
      <div v-if="shareOpen" class="gd-mask gs-mask is-above" @click.self="shareOpen = false">
        <div class="gd-panel gs-panel is-narrow" role="dialog" aria-modal="true" aria-labelledby="gs-share-title">
          <div class="gd-head">
            <span class="gc-state open">分享</span>
            <span class="gd-title-block">
              <span class="gd-title-kicker">朋友点开就能看，不用登录</span>
              <span class="gd-title" id="gs-share-title">{{ shareGroup?.title || '联单成交清单' }}</span>
            </span>
            <button class="icon-btn" aria-label="关闭" @click="shareOpen = false">
              <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round"><path d="M6 6l12 12M18 6L6 18"/></svg>
            </button>
          </div>
          <div class="gd-body">
            <p class="gs-hint">链接里是<b>这张联单</b>每笔单据的成交日期、卖出价、货品成本、手续费、运费、到手价和利润。<b>不含买家昵称和订单号。</b></p>
            <div v-if="shareLoading" class="gs-loading">正在读取链接…</div>
            <template v-else>
              <div v-if="shareInfo.active" class="gs-link">
                <input class="input" :value="shareInfo.url" readonly @focus="$event.target.select()" />
                <button type="button" class="btn btn-sm btn-primary" @click="copyShareLink">复制</button>
              </div>
              <p v-else class="gs-hint muted">还没有生成链接。生成后 7 天内有效，随时可以停止。</p>
              <p v-if="shareInfo.active && shareInfo.expires_at" class="gs-expire">有效期至 {{ shareInfo.expires_at }}</p>
              <p v-if="shareInfo.active && shareIsPrivate" class="gs-warn">
                这是内网地址，朋友那边打不开。填一次你的反代域名，之后生成的链接就都是公网地址了。
                <b class="gs-warn-link" @click="emit('goto-settings', 'origin')">去设置 →</b>
              </p>
              <div v-if="shareErr" class="tip err" role="alert">{{ shareErr }}</div>
            </template>
          </div>
          <div class="gd-foot">
            <button v-if="shareInfo.active" class="btn btn-sm btn-danger" :disabled="shareBusy" @click="stopShare">停止分享</button>
            <button class="btn btn-sm" :disabled="shareBusy || shareLoading" @click="createShare">
              {{ shareInfo.active ? '重新生成' : '生成链接' }}
            </button>
            <button class="btn btn-sm btn-primary" @click="shareOpen = false">完成</button>
          </div>
        </div>
      </div>
    </Teleport>
  </div>
</template>
