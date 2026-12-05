// 客户端状态：服务端副本 + 浏览器缓存。
//
// 原则：**服务端（data/xianyu.db 里的 client_state 表）是权威副本，
// localStorage 只是缓存和临时草稿**。清站点数据、换设备、用隐私模式打开，
// 都不能让用户敲过的内容消失。
//
// 两类内容：
//   prefs —— 界面偏好（明细排序、表格列显隐）。改动少，去抖 600ms 上传。
//   draft —— 未提交的录单草稿。边打字边存，本地同步写、服务端去抖 800ms 上传。
//
// 离线时本地缓存继续当「临时副本」用，并在 localStorage 留一个待上传标记，
// 恢复网络后（online 事件 / 下次打开 / 下次保存）自动补传，不会静默丢弃。

import { api } from './api'
import { currentShopId } from './shopId'

// 老版本用的键名，直接沿用，避免升级后把用户已有的缓存当成「没有缓存」。
const LEGACY_KEYS = { sort: 'xy_sort', columns: 'xy_columns' }
const CACHE_PREFIX = 'xy_pref_'
const PENDING_PREFIX = 'xy_pending:'
const DRAFT_KEY_BASE = 'xy_record_draft'   // 旧版本是全局键，升级时一次性转到当前店铺名下

function safeGet(key) {
  try { return localStorage.getItem(key) } catch (e) { return null }
}
function safeSet(key, value) {
  try { localStorage.setItem(key, value) } catch (e) { /* 隐私模式：仅内存生效 */ }
}
function safeDel(key) {
  try { localStorage.removeItem(key) } catch (e) { /* ignore */ }
}

function cacheKey(name) {
  return LEGACY_KEYS[name] || CACHE_PREFIX + name
}

// 待上传标记里存的是「本地改动时间」，既当脏标记也当并发时的先后依据。
function markPending(name, at) {
  safeSet(PENDING_PREFIX + name, String(at))
}
function pendingAt(name) {
  return Number(safeGet(PENDING_PREFIX + name) || 0) || 0
}

function isPlainBody(v) {
  return v !== null && typeof v === 'object'
}

// ---------- 界面偏好 ----------

export function readPref(name, fallback) {
  const raw = safeGet(cacheKey(name))
  if (raw == null) return fallback
  try {
    const v = JSON.parse(raw)
    return v == null ? fallback : v
  } catch (e) {
    return fallback
  }
}

// 这台设备是否已经有偏好缓存。首访/清缓存后为 false，
// 调用方据此决定「要不要等一次服务端同步再渲染」，避免首屏用默认值闪一下。
export function hasPrefCache() {
  for (const name of Object.keys(LEGACY_KEYS)) {
    if (safeGet(cacheKey(name)) != null) return true
  }
  return false
}

let flushTimer = null
function scheduleFlush() {
  clearTimeout(flushTimer)
  flushTimer = setTimeout(flushPrefs, 600)
}

// writePref 写本地缓存并标记待同步，稍后合并上传。
export function writePref(name, value) {
  if (!isPlainBody(value)) return
  const at = Date.now()
  safeSet(cacheKey(name), JSON.stringify(value))
  markPending(name, at)
  scheduleFlush()
}

// pendingPrefNames 列出还没上传的偏好名，跳过草稿标记。
function pendingPrefNames() {
  const names = []
  for (const name of Object.keys(LEGACY_KEYS)) {
    if (pendingAt(name)) names.push(name)
  }
  try {
    for (let i = 0; i < localStorage.length; i++) {
      const k = localStorage.key(i) || ''
      if (!k.startsWith(PENDING_PREFIX)) continue
      const name = k.slice(PENDING_PREFIX.length)
      // 草稿的标记形如 draft:<店铺号>，由 flushDraft 单独处理，不能当偏好上传
      if (name === 'draft' || name.startsWith('draft:') || names.includes(name)) continue
      names.push(name)
    }
  } catch (e) { /* ignore */ }
  return names
}

// 把本机待上传的偏好推上去。网络失败就保留标记，下次再试（不弹错、不丢数据）。
async function flushPrefs() {
  for (const name of pendingPrefNames()) {
    const at = pendingAt(name)
    const raw = safeGet(cacheKey(name))
    if (raw == null) { safeDel(PENDING_PREFIX + name); continue }
    let body
    try { body = JSON.parse(raw) } catch (e) { safeDel(PENDING_PREFIX + name); continue }
    if (!isPlainBody(body)) { safeDel(PENDING_PREFIX + name); continue }
    try {
      await api.saveClientState({ scope: 'prefs', name, body, saved_at: at })
      // 上传期间用户又改了一次时，标记已被刷新，这里不能清掉新的改动
      if (pendingAt(name) === at) safeDel(PENDING_PREFIX + name)
    } catch (e) {
      return // 网络/服务不可用：留着标记等下次
    }
  }
}

let syncPromise = null
// 启动时和服务端对一次账：服务端的值覆盖本地缓存（本机未上传的改动除外）。
// 只影响「下次进入页面」时读到的值，不打断当前正在看的列表。
export function syncPrefs() {
  if (syncPromise) return syncPromise
  syncPromise = (async () => {
    try {
      const r = await api.clientState('prefs')
      const items = Array.isArray(r && r.items) ? r.items : []
      for (const it of items) {
        if (!it || !it.name || !isPlainBody(it.body)) continue
        if (pendingAt(it.name)) continue // 本机有未上传的改动，以本机为准
        safeSet(cacheKey(it.name), JSON.stringify(it.body))
      }
    } catch (e) {
      // 离线 / 未登录：直接用缓存，不影响使用
    }
    await flushPrefs()
  })()
  return syncPromise
}

// ---------- 录单草稿 ----------
//
// 草稿按店铺隔离：A 店填了一半的内容不能跑到 B 店的录入弹窗里。
// 本地缓存键、待上传标记、服务端记录三者的店铺口径必须一致，
// 否则跨店串内容比「丢草稿」更严重。

function draftKey() {
  return `${DRAFT_KEY_BASE}:${currentShopId() || 0}`
}
function draftAtKey() {
  return `${draftKey()}:at`
}
// 待上传标记带上店铺号：用的还是当前店铺的 X-Shop-Id，标记必须同口径。
function draftPendingKey() {
  return `draft:${currentShopId() || 0}`
}

let draftTimer = null
function scheduleDraftFlush() {
  clearTimeout(draftTimer)
  draftTimer = setTimeout(flushDraft, 800)
}

// readDraft 读取当前店铺草稿，并把旧版全局草稿迁移过来。
export function readDraft() {
  let raw = safeGet(draftKey())
  let at = Number(safeGet(draftAtKey()) || 0) || 0
  if (raw == null) {
    // 升级兼容：旧版本只有一份全局草稿，第一次读到就转到当前店铺名下，
    // 免得升级后用户眼前那份没保存的录入内容凭空消失。
    const legacy = safeGet(DRAFT_KEY_BASE)
    if (legacy) {
      raw = legacy
      at = Number(safeGet(DRAFT_KEY_BASE + '_at') || 0) || 0
      safeSet(draftKey(), legacy)
      safeSet(draftAtKey(), String(at))
      safeDel(DRAFT_KEY_BASE)
      safeDel(DRAFT_KEY_BASE + '_at')
    }
  }
  if (raw == null) return null
  try {
    const form = JSON.parse(raw)
    if (!isPlainBody(form)) return null
    return { form, savedAt: at }
  } catch (e) {
    return null
  }
}

// 把草稿写回本地缓存（从服务端取回时用），不算新的本地改动。
export function cacheDraft(form, savedAt) {
  if (!isPlainBody(form)) return
  safeSet(draftKey(), JSON.stringify(form))
  safeSet(draftAtKey(), String(savedAt || Date.now()))
}

// 本地立即写（关掉弹窗也不丢），服务端去抖 800ms 再写。
export function writeDraft(form) {
  if (!isPlainBody(form)) return
  const at = Date.now()
  safeSet(draftKey(), JSON.stringify(form))
  safeSet(draftAtKey(), String(at))
  markPending(draftPendingKey(), at)
  scheduleDraftFlush()
}

// flushDraft 上传未同步的草稿，成功后清掉待同步标记。
async function flushDraft() {
  const pendingKey = draftPendingKey()
  const at = pendingAt(pendingKey)
  if (!at) return
  const d = readDraft()
  if (!d) { safeDel(PENDING_PREFIX + pendingKey); return }
  try {
    await api.saveClientState({
      scope: 'draft',
      name: 'record',
      body: { form: d.form, saved_at: d.savedAt || at },
      saved_at: d.savedAt || at
    })
    if (pendingAt(pendingKey) === at) safeDel(PENDING_PREFIX + pendingKey)
  } catch (e) {
    // 离线：本地缓存就是临时副本，恢复网络后补传
  }
}

// 服务端草稿。拿不到（离线 / 未登录）时返回 null，调用方继续用本地缓存。
export async function fetchDraft() {
  try {
    const r = await api.clientState('draft')
    const items = Array.isArray(r && r.items) ? r.items : []
    const it = items.find(x => x && x.name === 'record')
    if (!it || !isPlainBody(it.body)) return null
    const form = it.body.form
    if (!isPlainBody(form)) return null
    return { form, savedAt: Number(it.body.saved_at) || 0, updatedAt: it.updated_at || '' }
  } catch (e) {
    return null
  }
}

// 保存成功 / 用户主动清空：本地和服务端一起清，避免下次又冒出来。
export function clearDraft() {
  safeDel(draftKey())
  safeDel(draftAtKey())
  safeDel(PENDING_PREFIX + draftPendingKey())
  try {
    api.clearClientState('draft', 'record').catch(() => {})
  } catch (e) { /* ignore */ }
}

if (typeof window !== 'undefined') {
  // 网络恢复后自动补传，不用等用户再操作一次
  window.addEventListener('online', () => {
    flushPrefs()
    flushDraft()
  })
}
