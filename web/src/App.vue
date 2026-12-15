<script setup>
import { ref, computed, reactive, watch, nextTick, onMounted, onUnmounted, defineComponent, defineAsyncComponent, shallowRef, h } from 'vue'
import Overview from './views/Overview.vue'

// 首屏只加载概览；明细 / 联单 / 设置按需异步加载，减小首屏 JS。
const PageSkeleton = {
  name: 'PageSkeleton',
  render() {
    return h('div', { class: 'page' }, [
      h('div', { class: 'card', style: 'height:120px' }),
      h('div', { class: 'card', style: 'height:200px' })
    ])
  }
}
// 分包加载失败不能停在骨架上：给一个明确的失败态 + 可点的出口，
// 否则用户只会看到两块空白卡片，既不知道发生了什么也无法自救。
const LoadFailed = defineComponent({
  name: 'LoadFailed',
  emits: ['retry'],
  setup(_, { emit }) {
    return () => h('div', { class: 'page' }, [
      h('div', { class: 'card load-failed' }, [
        h('div', { class: 'load-failed-ico' }, [
          h('svg', { width: 26, height: 26, viewBox: '0 0 24 24', fill: 'none', stroke: 'currentColor',
            'stroke-width': 2, 'stroke-linecap': 'round', 'stroke-linejoin': 'round' },
          [h('path', { d: 'M10.3 3.6 1.8 18a2 2 0 0 0 1.7 3h17a2 2 0 0 0 1.7-3L13.7 3.6a2 2 0 0 0-3.4 0z' }),
            h('line', { x1: 12, y1: 9, x2: 12, y2: 13 }), h('line', { x1: 12, y1: 17, x2: 12.01, y2: 17 })])
        ]),
        h('div', { class: 'load-failed-title' }, '页面没能加载出来'),
        h('div', { class: 'load-failed-sub' }, '网络中断或程序刚更新过，重新载入即可继续。'),
        h('div', { class: 'load-failed-actions' }, [
          h('button', { class: 'btn btn-primary', onClick: () => emit('retry') }, '重试'),
          h('button', { class: 'btn btn-quiet', onClick: () => location.reload() }, '重新载入')
        ])
      ])
    ])
  }
})

// 分包缓存：同一次会话里只取一次；失败则清掉，重试时会重新发请求
// （浏览器的模块注册表会把失败的 import 永久记为 rejected，必须靠这个换新的入口）。
const chunkCache = new Map()
// loadChunk 缓存动态导入结果，加载失败时移除缓存以允许重试。
function loadChunk(key, loader) {
  if (chunkCache.has(key)) return chunkCache.get(key)
  const p = loader()
  chunkCache.set(key, p)
  p.catch(() => chunkCache.delete(key))
  return p
}

// 自己实现「加载中 / 失败 / 已就绪」三态，不用 defineAsyncComponent。
// 原因：它把失败判定交给内部 onError/timeout 时序，一旦请求既不成功也不失败
// （被网关挂住、被拦截、离线卡住），页面就会永远停在骨架上——正是用户看到的「空白」。
// 这里额外加 8 秒兜底：迟迟不落地就按失败处理，宁可给出口也不让人干等。
const lazyView = (key, loader) => defineComponent({
  name: 'LazyView',
  props: { refreshKey: { type: Number, default: 0 } },
  setup(props, { attrs }) {
    const comp = shallowRef(null)
    const failed = ref(false)
    let tries = 0
    let watchdog = 0
    // clear 取消动态组件加载超时计时器。
    const clear = () => { if (watchdog) { clearTimeout(watchdog); watchdog = 0 } }
    // run 启动动态组件加载并在超时后显示失败占位。
    const run = () => {
      clear()
      // 兜底：8 秒还没落地就按失败处理，宁可给出口也不让人干等
      watchdog = setTimeout(() => { if (!comp.value) failed.value = true }, 8000)
      loadChunk(key, loader).then((m) => {
        comp.value = m && (m.default || m)
        clear()
      }).catch(() => {
        // 自动重试两次：网络抖一下、部署瞬间 502 多半就此恢复
        if (++tries <= 2) { setTimeout(run, 400 * tries); return }
        clear()
        failed.value = true
      })
    }
    run()
    onUnmounted(clear)
    // retry 重置失败状态并重新加载动态组件。
    const retry = () => { tries = 0; failed.value = false; run() }
    return () => {
      if (failed.value) return h(LoadFailed, { onRetry: retry })
      const c = comp.value
      if (!c) return h(PageSkeleton)
      // attrs 里是父组件挂的监听（@edit / @notify 等），必须原样透传
      return h(c, { ...attrs, refreshKey: props.refreshKey })
    }
  }
})
// 懒加载的视图分包：loader 只写一次，预取与路由共用同一份
const viewLoaders = {
  records: () => import('./views/Records.vue'),
  groups: () => import('./views/Groups.vue'),
  consign: () => import('./views/Consign.vue'),
  afterSales: () => import('./views/AfterSales.vue'),
  operations: () => import('./views/Operations.vue'),
  settings: () => import('./views/Settings.vue')
}
const Records = lazyView('records', viewLoaders.records)
const Settings = lazyView('settings', viewLoaders.settings)
const Groups = lazyView('groups', viewLoaders.groups)
const Consign = lazyView('consign', viewLoaders.consign)
const AfterSales = lazyView('afterSales', viewLoaders.afterSales)
const Operations = lazyView('operations', viewLoaders.operations)

// 录入弹窗和工具面板不属于首屏：先让概览和导航出来，再在空闲时预取。
// 真正打开时若网络较慢会继续显示原页面，不在启动阶段阻塞首屏。
const panelLoaders = {
  recordModal: () => import('./components/RecordModal.vue'),
  commandPalette: () => import('./components/CommandPalette.vue'),
  priceCalc: () => import('./components/PriceCalc.vue'),
  reportPanel: () => import('./components/ReportPanel.vue')
}
// lazyPanel 创建按需加载的面板组件，避免首屏一次下载所有浮层。
function lazyPanel(key) {
  return defineAsyncComponent({
    loader: () => loadChunk('panel:' + key, panelLoaders[key]),
    delay: 80,
    timeout: 15000,
    onError(_err, retry, fail, attempts) {
      if (attempts <= 2) setTimeout(retry, 300 * attempts)
      else fail()
    }
  })
}
const RecordModal = lazyPanel('recordModal')
const CommandPalette = lazyPanel('commandPalette')
const PriceCalc = lazyPanel('priceCalc')
const ReportPanel = lazyPanel('reportPanel')
import ConfirmHost from './components/ConfirmHost.vue'
import { closeUpdateProgress, updateProgressState } from './updateProgress'
// 更新窗口只在真要显示时才加载，不占首屏体积
const UpdateProgressDialog = defineAsyncComponent(() => import('./components/UpdateProgressDialog.vue'))
import LoginView from './components/LoginView.vue'
import { api } from './api'
import { currentConfirm, settleConfirm } from './confirm'
import { themeMode } from './theme'
import {
  claimDailyUpdateCheck,
  updateReleaseNotified,
  markUpdateReleaseNotified
} from './updatePreferences'
import ShopSwitcher from './components/ShopSwitcher.vue'
import SiteFooter from './components/SiteFooter.vue'
import { activeId as activeShopId, loadShops, shops, globalSession, hasAnyPassword } from './shopStore'
import { allShopsMode } from './shopScope'
import { shopPickedThisSession, clearShopPicked, setShopId } from './shopId'
import { syncPrefs } from './clientState'
import { gfStatus, gfPanelOpen, gfRebindRequest } from './gfState'
import { applyPageMeta } from './seo'
import {
  online, connected, onRealtime, connectRealtime, disconnectRealtime, clientId
} from './realtime'

const authChecking = ref(true)
const needLogin = ref(false)
const authEnabled = ref(false)
// 首屏超过 6 秒还停在加载态：大概率是服务刚重启 / 网络半断，把出口给出来，
// 不能让用户对着一个转圈的白屏干等。
const slowBoot = ref(false)
let slowBootTimer = 0
let dailyUpdateTimer = 0
let inputBlurTimer = 0
const inputFocused = ref(false)
const KEYBOARD_INPUT_SELECTOR = [
  'input:not([type="button"]):not([type="submit"]):not([type="reset"]):not([type="checkbox"]):not([type="radio"]):not([type="range"]):not([type="color"]):not([type="file"])',
  'textarea',
  '[contenteditable]:not([contenteditable="false"])'
].join(', ')
// isKeyboardInput 判断目标元素是否会接收文字输入。
function isKeyboardInput(target) {
  return target instanceof HTMLElement && target.matches(KEYBOARD_INPUT_SELECTOR)
}
// syncInputFocus 记录当前是否有输入框聚焦，供全局快捷键避让。
function syncInputFocus() {
  inputFocused.value = isKeyboardInput(document.activeElement)
}
// onInputFocusIn 在输入框获得焦点时更新快捷键避让状态。
function onInputFocusIn(event) {
  if (!isKeyboardInput(event.target)) return
  if (inputBlurTimer) clearTimeout(inputBlurTimer)
  inputFocused.value = true
}
// onInputFocusOut 在输入框失焦后重新检查实际焦点元素。
function onInputFocusOut(event) {
  if (!isKeyboardInput(event.target)) return
  if (inputBlurTimer) clearTimeout(inputBlurTimer)
  // 焦点可能从一个输入框直接移到另一个，等浏览器更新 activeElement 后再判断
  inputBlurTimer = window.setTimeout(syncInputFocus, 0)
}
// hardReload 先注销旧 Service Worker，再强制刷新页面以获取最新入口资源。
function hardReload() {
  try { location.reload() } catch (e) { location.href = '/' }
}

// 同步状态横幅：顶栏那个 6px 小圆点太容易被忽略，断线后别人改了数据，
// 自己这边一直不刷新却不知道为什么。这里给一条明确的说明。
// 只对「连上过又断了」提示，首屏建连期间不误报；恢复后再亮 1.8 秒收尾。
const highlightId = ref(0)          // 刚保存的记录 id，传给明细页做定位高亮
const syncState = ref('ok')          // ok | down | back
let syncDownTimer = 0
let syncBackTimer = 0
// 以「注册监听那一刻」的状态作为初值：连接可能在本组件挂载前就已建立，
// 只靠 watch 的上升沿会漏掉，导致断线时误判成「从没连上过」而不提示。
let syncEverUp = connected.value
watch(connected, (up) => {
  if (up) {
    clearTimeout(syncDownTimer)
    syncEverUp = true
    if (syncState.value === 'down') {
      syncState.value = 'back'
      clearTimeout(syncBackTimer)
      syncBackTimer = setTimeout(() => { syncState.value = 'ok' }, 1800)
    }
    return
  }
  if (!syncEverUp) return
  clearTimeout(syncDownTimer)
  syncDownTimer = setTimeout(() => {
    if (!connected.value) { syncState.value = 'down'; clearTimeout(syncBackTimer) }
  }, 2000)
}, { immediate: true })

// checkAuth 读取登录状态，并判断当前店铺是否需要先进入登录页。
async function checkAuth() {
  try {
    const s = await api.authStatus()
    authEnabled.value = !!s.global || (s.shops || []).some(x => x.has_password)
    hasAnyPassword.value = authEnabled.value
    // 有会话但不是全局会话 → 被锁在单店；没会话时按可自由切换处理（登录后会纠正）
    globalSession.value = !s.has_session || !!s.global_session
    if (!globalSession.value) allShopsMode.value = false
    const hasSession = !!s.has_session
    const shopCount = (s.shops || []).length
    let picked = 0
    try { picked = parseInt(localStorage.getItem('xy-shop') || '0', 10) || 0 } catch (e) { picked = 0 }

    // 本地可能残留已经不存在的店铺 id（换库、恢复备份、换设备都会出现）。
    // 带着它请求会一直 400，页面全是 0，看起来像数据丢了；这里按店铺列表校验，
    // 无效就清掉并回落到默认店，不让用户自己去清站点数据。
    if (picked && !(s.shops || []).some((x) => x.id === picked)) {
      picked = 0
      setShopId(0)
      clearShopPicked()
    }

    // 只要系统里有任何一个店铺设了密码，每次新开会话都必须先选店——
    // 否则会直接进上次那家，别人拿到链接就绕过了店铺选择。
    const anyShopPwd = (s.shops || []).some(x => x.has_password)
    const pickedThisSession = shopPickedThisSession()

    // 只有一个店铺、且没有任何店铺密码时，不必每次选，自动进入
    if (shopCount === 1 && !picked && !anyShopPwd) {
      picked = s.shops[0].id
      try { localStorage.setItem('xy-shop', String(picked)) } catch (e) {}
    }
    const needPick = anyShopPwd ? !pickedThisSession : !picked
    needLogin.value = (s.global && !hasSession) || needPick
  } catch (e) {
    needLogin.value = false
  } finally {
    authChecking.value = false
  }
}
// onUnauthorized 收到 401 时关闭编辑浮层并显示登录页。
function onUnauthorized() { needLogin.value = true; showModal.value = false }

// 首屏不一次性拉取所有视图和弹窗。只对用户即将进入的导航做轻量预取，
// 既保留点击后的即时反馈，也避免移动网络首访时无意义地下载全部分包。
function prefetchView(key) {
  if (navigator.onLine === false || !viewLoaders[key]) return
  try { loadChunk(key, viewLoaders[key]).catch(() => {}) } catch (e) { /* 忽略预取失败 */ }
}
// prefetchPanel 在用户可能打开前预取面板代码，失败时保持静默。
function prefetchPanel(key) {
  if (navigator.onLine === false || !panelLoaders[key]) return
  try { loadChunk('panel:' + key, panelLoaders[key]).catch(() => {}) } catch (e) { /* 忽略预取失败 */ }
}

// ---------- 多人实时同步 ----------
// 收到「别人」的变更后自动重拉当前视图；自己触发的变更已由本地流程刷新，跳过。
// 批量操作会连续产生多条事件，用 2.5s 节流避免提示刷屏。
let offRealtime = null
let lastSyncToast = 0
// 别人连续改了好几条时，事件会一条条来；每条都触发整页重拉就是白白多拉几次。
// 300ms 内合并成一次刷新，体感完全一样，请求量按事件数下降。
let bumpTimer = null
let bumpPending = false
// bumpCoalesced 合并短时间内的多个刷新信号，避免级联重复请求。
function bumpCoalesced() {
  if (bumpTimer) clearTimeout(bumpTimer)
  bumpTimer = setTimeout(() => {
    bumpTimer = null
    // 页面在后台时先攒着：后台刷新既看不见，又白白占带宽和手机电量
    if (document.hidden) { bumpPending = true; return }
    bump()
  }, 300)
}
// onVisibilityChange 在页面重新可见时恢复实时连接和待处理刷新。
function onVisibilityChange() {
  if (!document.hidden && bumpPending) { bumpPending = false; bump() }
}
document.addEventListener('visibilitychange', onVisibilityChange)

// ---------- 切页进度条 ----------
// 分包已经在缓存里时切页是瞬时的，这时候闪一下细条反而脏，所以只给「真的在等」的情况
// 显示：等满 120ms 才出现，越接近 90% 走得越慢，视图挂载后再补到 100% 淡出。
const routeBar = reactive({ active: false, pct: 0 })
let routeBarDelay = 0
let routeBarTick = 0
let routeBarSeq = 0
// beginRouteProgress 开始计时；120ms 内切完则不会真的显示进度条。
function beginRouteProgress() {
  const seq = ++routeBarSeq
  clearTimeout(routeBarDelay)
  routeBarDelay = setTimeout(() => {
    if (seq !== routeBarSeq) return
    routeBar.active = true
    routeBar.pct = 30
    routeBarTick = setInterval(() => {
      routeBar.pct = Math.min(90, routeBar.pct + Math.max(1, (90 - routeBar.pct) * 0.14))
    }, 160)
  }, 120)
}
// endRouteProgress 收尾并淡出；重复调用只认最后一次切换。
function endRouteProgress() {
  routeBarSeq++
  clearTimeout(routeBarDelay)
  if (!routeBar.active) return
  clearInterval(routeBarTick)
  routeBar.pct = 100
  setTimeout(() => { routeBar.active = false; routeBar.pct = 0 }, 280)
}

// ---------- 新记录胶囊 ----------
// 别人写入数据时，如果用户正读到列表深处，直接重拉会让人失去位置；
// 先攒着并提示「↑ N 条新记录」，点击或自己滑回顶部时再统一刷新。
const pendingChanges = ref(0)
const changeHoldViews = new Set(['overview', 'records', 'groups', 'consign'])
// holdChangesUntilTop 判断当前是否该把变更攒起来而不是立即重拉。
function holdChangesUntilTop() {
  return window.scrollY > 240 && changeHoldViews.has(view.value) && !needLogin.value
}
// applyPendingChanges 应用攒下的变更并清空提示。
function applyPendingChanges() {
  if (!pendingChanges.value) return
  pendingChanges.value = 0
  bumpPending = false
  bump()
}
// jumpToNewRecords 回到顶部并立即刷新。
function jumpToNewRecords() {
  try { window.scrollTo({ top: 0, behavior: 'smooth' }) } catch (e) { window.scrollTo(0, 0) }
  applyPendingChanges()
}

// 顶栏闲鱼状态点：在任意页面都能看到绑定是否失效，点一下直达绑定弹窗
async function loadGfStatus() {
  try {
    const s = await api.goofishStatus()
    gfStatus.value = {
      logged_in: !!s.logged_in,
      session_valid: !!s.session_valid,
      order_api_valid: !!s.order_api_valid,
      expired: !!s.expired,
      sync_error: s.sync_error || '',
      nick: s.nick || '',
      bridge_online: !!s.bridge_online
    }
  } catch (e) { /* 未选店 / 未登录时顶栏不显示状态，不影响主流程 */ }
}
// openGfPanel 打开闲鱼同步面板，可选择直接进入重新绑定流程。
function openGfPanel(rebind = false) {
  switchView('settings')
  gfRebindRequest.value = !!rebind
  gfPanelOpen.value = true
}
const gfBad = computed(() => !!gfStatus.value.expired || !!gfStatus.value.sync_error)
const gfText = computed(() => gfBad.value ? '需恢复' : (gfStatus.value.order_api_valid ? '闲鱼' : (gfStatus.value.logged_in ? '待检测' : '去绑定')))
const gfAriaLabel = computed(() => `闲鱼绑定状态：${gfText.value}`)
const gfTip = computed(() => {
  if (gfBad.value) return '闲鱼登录已失效：' + (gfStatus.value.sync_error || '请在浏览器中重新登录闲鱼') + '，点击查看恢复方式'
  if (gfStatus.value.order_api_valid) return `闲鱼订单接口可用「${gfStatus.value.nick}」，点击查看同步状态`
  if (gfStatus.value.logged_in) return '闲鱼凭证存在，但订单接口尚未验证，点击查看'
  return '闲鱼未绑定，点击去绑定'
})

// startRealtime 订阅服务器实时事件并展示同步状态或变更提示。
function startRealtime() {
  connectRealtime()
  offRealtime = onRealtime((ev) => {
    if (!ev || ev.kind !== 'change') return
    // 闲鱼自动同步失败：Cookie 失效，主动弹醒目提示，不用等用户手动同步才发现
    if (ev.path === '/api/goofish/status') {
      loadGfStatus()
      if (!/失败|失效/.test(ev.summary || '')) {
        bump()
        return
      }
      notify(ev.summary || '闲鱼同步失效，请在浏览器中重新登录闲鱼', true,
        { label: '去绑定', ttl: 15000, run: () => openGfPanel(true) },
        { tone: 'error' })
      bump()
      return
    }
    if (ev.actor && ev.actor === clientId) return
    // 用户正读到列表深处：先攒着，顶部出胶囊，别把他正在看的内容换掉
    if (holdChangesUntilTop()) {
      pendingChanges.value = Math.min(99, pendingChanges.value + 1)
      return
    }
    bumpCoalesced()
    // 正在编辑时提醒冲突风险，但不打断输入
    const now = Date.now()
    if (now - lastSyncToast < 2500) return
    lastSyncToast = now
    notify(`其他成员${ev.summary || '更新了数据'}，已自动刷新`, false, null, { tone: 'info' })
  })
}

// 切换店铺后所有视图都要重拉：refreshKey 是既有的一级刷新开关，
// 复用它可以保证不留下任何按旧店铺渲染的残留状态。
// 切店要做两件事：刷新所有视图 + 换一条实时事件流。
// 不换流的话，会继续收到上一个店铺的变更通知并触发无意义刷新。
watch(activeShopId, () => {
  // 切店必须清掉上一家店的「跳转过滤」：商品名 / 归一化键 / 预设类型 / 定位记录
  // 都属于旧店，留着会让新店的明细被旧条件卡住（看起来像只有一两条数据）。
  focusQuery.value = ''
  focusNorm.value = ''
  focusType.value = ''
  highlightId.value = 0
  // 当前页 key 已包含 activeShopId，切店会立即重建并自行拉取新店数据。
  // 这里再 bump 一次只会让旧页面先发一轮、再到新页面发同一轮，增加点击后的主线程工作。
  loadTodoCount()
  loadGfStatus()
  connectRealtime()
})

// scheduleDailyUpdateCheck 延迟启动每日版本检查，避免阻塞首屏。
function scheduleDailyUpdateCheck(delay = 3500) {
  if (dailyUpdateTimer) clearTimeout(dailyUpdateTimer)
  dailyUpdateTimer = setTimeout(runDailyUpdateCheck, delay)
}

// runDailyUpdateCheck 每天最多检查一次新版本并提示用户。
async function runDailyUpdateCheck() {
  dailyUpdateTimer = 0
  if (!globalSession.value) return
  if (!claimDailyUpdateCheck()) return
  try {
    const result = await api.updateCheck()
    if (!result?.has_update || !result.latest || updateReleaseNotified(result)) return
    markUpdateReleaseNotified(result)
    // 每日检查只留这一条提示，点开直接到设置里的「在线更新」；
    // 独立的进度窗口只在点「立即更新」之后才出现。
    notify(
      `发现新版本 v${result.latest}，可前往设置查看更新`,
      false,
      { label: '查看更新', ttl: 12000, run: () => gotoSettings('version') },
      { tone: 'info', ttl: 12000 }
    )
  } catch (e) {
    // 每日检查在后台静默进行；断网或更新源暂时不可用时不在主界面打扰用户。
  }
}

watch([authChecking, needLogin], ([checking, login]) => {
  if (!checking && !login) scheduleDailyUpdateCheck()
}, { immediate: true })
onMounted(() => {
  slowBootTimer = setTimeout(() => { if (authChecking.value) slowBoot.value = true }, 6000)
  loadTodoCount()
  loadGfStatus()
  checkAuth()
  loadShops()
  startRealtime()
  // 界面偏好以服务端为准（data/ 里的 client_state），这里静默对一次账：
  // 本机只是缓存，换设备 / 清缓存后仍按上次的排序和列显隐来。
  syncPrefs()
  window.addEventListener('xy-unauthorized', onUnauthorized)
  window.addEventListener('hashchange', onHash)
  window.addEventListener('keydown', onGlobalKey)
  window.addEventListener('keydown', onShortcut)
  window.addEventListener('xy-update', onUpdate)
  window.addEventListener('beforeinstallprompt', onBeforeInstall)
  window.addEventListener('scroll', onScroll, { passive: true })
  window.addEventListener('touchstart', onPullStart, { passive: true })
  window.addEventListener('touchmove', onPullMove, { passive: false })
  window.addEventListener('touchend', onPullEnd, { passive: true })
  window.addEventListener('touchcancel', onPullEnd, { passive: true })
  window.addEventListener('focusin', onInputFocusIn)
  window.addEventListener('focusout', onInputFocusOut)
  window.addEventListener('paste', onPaste)
  setTimeout(consumeSharedImage, 500)
  // PWA shortcut「记一笔」：从桌面图标长按菜单进入时直接打开录入弹窗。
  // 用 replaceState 清掉参数，避免刷新后重复打开；share_target 的 ?share=1 走另一条链路。
  try {
    const params = new URLSearchParams(location.search)
    if (params.get('shortcut') === 'add' && !showModal.value) {
      params.delete('shortcut')
      const qs = params.toString()
      history.replaceState(null, '', location.pathname + (qs ? '?' + qs : '') + location.hash)
      openAdd()
    }
  } catch (e) { /* 参数解析失败时静默，不影响正常进入 */ }
  onScroll()
})
onUnmounted(() => {
  document.removeEventListener('visibilitychange', onVisibilityChange)
  clearTimeout(routeBarDelay)
  clearInterval(routeBarTick)
  if (bumpTimer) clearTimeout(bumpTimer)
  bumpTimer = null
  if (dailyUpdateTimer) clearTimeout(dailyUpdateTimer)
  dailyUpdateTimer = 0
  if (inputBlurTimer) clearTimeout(inputBlurTimer)
  inputBlurTimer = 0
  offRealtime?.()
  offRealtime = null
  disconnectRealtime()
  window.removeEventListener('xy-unauthorized', onUnauthorized)
  window.removeEventListener('hashchange', onHash)
  window.removeEventListener('keydown', onGlobalKey)
  window.removeEventListener('keydown', onShortcut)
  window.removeEventListener('xy-update', onUpdate)
  window.removeEventListener('beforeinstallprompt', onBeforeInstall)
  window.removeEventListener('scroll', onScroll)
  window.removeEventListener('touchstart', onPullStart)
  window.removeEventListener('touchmove', onPullMove)
  window.removeEventListener('touchend', onPullEnd)
  window.removeEventListener('touchcancel', onPullEnd)
  window.removeEventListener('focusin', onInputFocusIn)
  window.removeEventListener('focusout', onInputFocusOut)
  window.removeEventListener('paste', onPaste)
  document.body.classList.remove('overlay-open')
})
// onLoginSuccess 关闭登录页并刷新当前业务数据。
function onLoginSuccess() { needLogin.value = false; bump() }
// doLogout 调用服务端登出，并清理当前页面会话状态。
async function doLogout() {
  try { await api.logout() } catch (e) { /* ignore */ }
  clearShopPicked()
  needLogin.value = true
}

const validViews = ['overview', 'records', 'groups', 'consign', 'afterSales', 'operations', 'settings']
// hashView 将 URL 哈希规范化为受支持的页面名称。
const hashView = (h) => {
  const v = h.replace('#', '').replace('-add', '')
  return validViews.includes(v) ? v : 'overview'
}
const view = ref(hashView(location.hash))
watch([view, needLogin, authChecking], ([currentView, login, checking]) => {
  if (checking) return
  applyPageMeta(login ? 'login' : currentView, { canonicalPath: '/' })
}, { immediate: true })
const showModal = ref(location.hash.endsWith('-add'))
const viewOnly = ref(false)          // 弹窗是否以「只读查看」打开
const focusQuery = ref('')           // 从商品利润排行跳明细时要过滤的商品名
const focusNorm = ref('')            // 该商品的归一化名（product_norm），用于精确过滤整组单据
const focusType = ref('')            // 非空 = 跳过去时直接按类型过滤（如 unlinked 未挂成本）
const focusNonce = ref(0)            // 每次跳转自增：明细页挂载时也能收到，且连点同一商品仍会重新过滤
const consignTab = ref('sell')       // 从外部订单跳寄卖页时，直接打开对应账本
const consignFocusNonce = ref(0)
const operationsTab = ref('health')  // 设置页快捷入口可直接落到经营中心对应页签
const settingsFocusPanel = ref('')   // 待办跳设置时，直接打开同步或备份面板
const settingsFocusNonce = ref(0)
const editing = ref(null)
const sharedFile = ref(null)         // 分享目标 / 粘贴截图带入录入弹窗
const refreshKey = ref(0)
const toasts = ref([])
const focusGroupId = ref(null)   // 从明细点联单标签时，联动定位到该联单
let toastSeq = 0

// ---------- 命令面板 / 顶栏阴影 / 视图滚动记忆 ----------
const cmdOpen = ref(false)
const calcOpen = ref(false)   // 定价速算弹窗
const reportOpen = ref(false) // 周报月报面板
const calcPrefill = ref(null) // 定价速算带进录入弹窗的值
const todoCount = ref(0)      // 未挂成本卖单数，明细页脚标
const scrolled = ref(false)
const scrollPos = {}
let pendingScroll = null
// 回到顶部：手机端列表翻过一屏后，回顶只能一路往上划，给个按钮
const showToTop = ref(false)
// onScroll 根据滚动位置更新返回顶部按钮和吸顶状态。
function onScroll() {
  scrolled.value = window.scrollY > 4
  showToTop.value = window.scrollY > 420
  // 自己滑回顶部就不再拦着刷新：用户已经准备好看新内容了
  if (pendingChanges.value && window.scrollY < 80) applyPendingChanges()
}
// toTop 平滑滚动回页面顶部。
function toTop() {
  showToTop.value = false
  try { window.scrollTo({ top: 0, behavior: 'smooth' }) } catch (e) { window.scrollTo(0, 0) }
}

// 手机下拉刷新：只在页面顶部、没有弹窗时生效，跟手位移 + 松手回弹
// iOS 主屏幕 PWA（navigator.standalone）没有浏览器原生下拉刷新，
// 而全局 overscroll-behavior-y:none 会把系统的橡皮筋回弹也禁掉，
// 导致顶部下拉页面纹丝不动、毫无反馈。这个平台把橡皮筋还给系统：
// 页面跟手拉下来，我们的手势只负责阈值判定与触发数据刷新。
const isIOSStandalone = (() => {
  const ios = /iP(hone|ad|od)/.test(navigator.platform || '') ||
    (/MacIntel/.test(navigator.platform || '') && navigator.maxTouchPoints > 1)
  return ios && navigator.standalone === true
})()
if (isIOSStandalone) {
  document.documentElement.style.overscrollBehaviorY = 'auto'
  document.body.style.overscrollBehaviorY = 'auto'
}
const pullDist = ref(0)
const pullBusy = ref(false)
let pullStart = null   // { x, y }
let pullActive = false // 是否已判定成「下拉」，判定前不抢手势
// 所有浮层的遮罩类。少列一个，那个弹层里往下拖就会触发下拉刷新。
const OVERLAY_SELECTOR = '.modal-mask, .gd-mask, .gs-mask, .gp-mask, .cmd-mask, .cp-mask, .iv-mask, .ali-mask, .confirm-mask'
// pullBlocked 判断当前触摸位置是否处于可滚动区域等下拉刷新禁用场景。
function pullBlocked() {
  if (overlayOpen.value || needLogin.value) return true
  if (document.body.classList.contains('overlay-open')) return true
  return !!document.querySelector(OVERLAY_SELECTOR)
}
// 手指落在可滚动容器里（弹层正文、候选列表）时，这一下是要滚内容，不是下拉刷新。
// 只靠遮罩类判断不够：列表组件可能没有 mask 类，手势会把它抢走。
function touchInScroller(target) {
  let el = target
  while (el && el.nodeType === 1 && el !== document.body && el !== document.documentElement) {
    const oy = getComputedStyle(el).overflowY
    if ((oy === 'auto' || oy === 'scroll') && el.scrollHeight > el.clientHeight + 1) return true
    el = el.parentElement
  }
  return false
}
// onPullStart 记录移动端下拉刷新手势起点。
function onPullStart(e) {
  pullActive = false
  if (pullBusy.value || pullBlocked() || window.scrollY > 0 || e.touches.length !== 1) return
  if (touchInScroller(e.target)) return
  pullStart = { x: e.touches[0].clientX, y: e.touches[0].clientY }
}
// onPullMove 根据下拉距离更新刷新提示状态。
function onPullMove(e) {
  if (!pullStart) return
  const t = e.touches[0]
  const dy = t.clientY - pullStart.y
  const dx = t.clientX - pullStart.x
  if (!pullActive) {
    // 先判意图再抢手势：横向滑动（表格左右滑、侧滑）与轻点抖动都让给正常滚动，
    // 纵向要明显大于横向且超过 12px 才算下拉，避免「手一抖就刷新」。
    if (dy < 12) {
      if (dy < 0) pullStart = null
      return
    }
    if (Math.abs(dx) > dy * 0.9) { pullStart = null; return }
    pullActive = true
  }
  // iOS 主屏幕 PWA 不 preventDefault：橡皮筋由系统接管，页面跟手拉下来；
  // 其他平台继续拦截，避免与系统手势/滚动打架。
  if (e.cancelable && !isIOSStandalone) e.preventDefault()
  pullDist.value = Math.max(0, Math.min(96, dy * 0.5))
}
// onPullEnd 在达到阈值时触发刷新，并复位下拉手势。
function onPullEnd() {
  if (!pullStart) return
  pullStart = null
  pullActive = false
  if (pullDist.value >= 56) {
    pullBusy.value = true
    pullDist.value = 56
    bump()
    loadTodoCount()
    loadGfStatus()
    setTimeout(() => { pullBusy.value = false; pullDist.value = 0 }, 800)
  } else {
    pullDist.value = 0
  }
}

// ---------- PWA 安装提示 ----------
const installEvt = ref(null)
const showInstall = ref(false)
// 是否已以 PWA 独立窗口运行（装到桌面后 display-mode: standalone）
const isStandalone = typeof window !== 'undefined' && window.matchMedia
  ? window.matchMedia('(display-mode: standalone)').matches
  : false

// 批量导入面板：组件本身按需加载（首屏少背十几 KB），
// 加载失败给一条 toast，不要像以前那样卡在空白上。
const batchOpen = ref(false)
const BatchImportComp = shallowRef(null)
// openBatch 打开批量导入文件选择器。
async function openBatch() {
  if (!BatchImportComp.value) {
    try {
      const m = await import('./components/BatchImport.vue')
      BatchImportComp.value = m.default || m
    } catch (e) {
      notify('批量导入组件加载失败，请检查网络后重试', true)
      return
    }
  }
  batchOpen.value = true
}
// 装不装是用户自己的事，但不该无限期地劝：从第一次提示起最多劝 7 天，
// 之后自动不再出现（想装随时能从浏览器菜单装）。点「以后」则是永久不再提示。
const INSTALL_TTL = 7 * 24 * 60 * 60 * 1000
// installPromptExpired 判断用户是否在短期内关闭过安装提示。
function installPromptExpired() {
  let first = 0
  try { first = parseInt(localStorage.getItem('xy-install-first') || '0', 10) || 0 } catch (e) { first = 0 }
  if (!first) {
    try { localStorage.setItem('xy-install-first', String(Date.now())) } catch (e) { /* 隐私模式下写不进去，忽略 */ }
    return false
  }
  return Date.now() - first > INSTALL_TTL
}
// onBeforeInstall 接管浏览器安装事件并保存可延迟触发的提示。
function onBeforeInstall(e) {
  e.preventDefault()
  installEvt.value = e
  // 常驻入口可能晚于事件触发：把「可安装」状态同步给设置页
  exposeInstall()
  // 本次会话点过「以后」就不再自动弹横幅；设置页常驻入口始终可用
  try {
    if (sessionStorage.getItem('xy-install-session-dismissed')) return
  } catch (err) { /* 隐私模式下忽略，按正常流程提示 */ }
  if (installPromptExpired()) return
  showInstall.value = true
}
// doInstall 调用浏览器安装提示并处理用户选择。
async function doInstall() {
  if (!installEvt.value) return
  installEvt.value.prompt()
  const { outcome } = await installEvt.value.userChoice
  installEvt.value = null
  showInstall.value = false
  exposeInstall()
  notify(outcome === 'accepted' ? '已安装到桌面' : '已取消安装', false, null, { tone: outcome === 'accepted' ? 'success' : 'info' })
}
// dismissInstall 关闭安装提示并记录免打扰时间。
function dismissInstall() {
  showInstall.value = false
  // 「以后」= 本次会话不再提示，但不永久封死设置页入口：
  // 设置页是用户主动找来的，应始终能安装。清掉事件并同步状态，避免入口显示「可安装」却调不动。
  installEvt.value = null
  // 会话内不再自动弹（刷新后首次访问仍可提示一次），但设置页常驻入口不受影响
  try { sessionStorage.setItem('xy-install-session-dismissed', '1') } catch (e) { /* 隐私模式忽略 */ }
  exposeInstall()
}
// 把安装能力暴露给设置页等深层组件（事件对象不可序列化，用全局桥接而非 props 链）
function exposeInstall() {
  if (typeof window === 'undefined') return
  window.__xyInstall = {
    available: !!installEvt.value && !isStandalone,
    installed: isStandalone,
    run: () => doInstall()
  }
  window.dispatchEvent(new Event('xy-install-ready'))
}
exposeInstall()

// 任意遮罩层（录单弹窗 / 确认框）打开时锁住背景滚动，
// 避免桌面端出现双滚动条、移动端背景滚动穿透
const overlayOpen = computed(() => showModal.value || !!currentConfirm.value || cmdOpen.value || batchOpen.value || calcOpen.value || reportOpen.value)
watch(overlayOpen, (open) => {
  document.body.classList.toggle('overlay-open', open)
}, { immediate: true })

const navItems = [
  { key: 'overview', label: '概览', icon: 'M3 12h4l3-8 4 16 3-8h4' },
  { key: 'records', label: '明细', icon: 'M4 6h16M4 12h16M4 18h16' },
  { key: 'groups', label: '联单', icon: 'M10 13a5 5 0 0 0 7.5.5l3-3a5 5 0 0 0-7-7l-1.7 1.7M14 11a5 5 0 0 0-7.5-.5l-3 3a5 5 0 0 0 7 7l1.7-1.7' },
  { key: 'consign', label: '寄卖', icon: 'M17 21v-2a4 4 0 0 0-4-4H5a4 4 0 0 0-4 4v2M9 11a4 4 0 1 0 0-8 4 4 0 0 0 0 8zM23 21v-2a4 4 0 0 0-3-3.9M16 3.1a4 4 0 0 1 0 7.8' },
  { key: 'afterSales', label: '售后', icon: 'M9 14l-4-4 4-4M3 10h11a5 5 0 0 1 0 10H9' },
  { key: 'operations', label: '经营', icon: 'M4 20V10M10 20V4M16 20v-7M22 20H2' },
  { key: 'settings', label: '设置', icon: 'M12 15a3 3 0 1 0 0-6 3 3 0 0 0 0 6zM19.4 15a1.6 1.6 0 0 0 .3 1.8l.1.1-2.8 2.8-.1-.1a1.6 1.6 0 0 0-1.8-.3 1.6 1.6 0 0 0-1 1.5V21h-4v-.2a1.6 1.6 0 0 0-1-1.5 1.6 1.6 0 0 0-1.8.3l-.1.1-2.8-2.8.1-.1a1.6 1.6 0 0 0 .3-1.8 1.6 1.6 0 0 0-1.5-1H3v-4h.2a1.6 1.6 0 0 0 1.5-1 1.6 1.6 0 0 0-.3-1.8l-.1-.1 2.8-2.8.1.1a1.6 1.6 0 0 0 1.8.3H9a1.6 1.6 0 0 0 1-1.5V3h4v.2a1.6 1.6 0 0 0 1 1.5 1.6 1.6 0 0 0 1.8-.3l.1-.1 2.8 2.8-.1.1a1.6 1.6 0 0 0-.3 1.8V9a1.6 1.6 0 0 0 1.5 1H21v4h-.2a1.6 1.6 0 0 0-1.4 1z' }
]
const mobileNavItems = navItems.filter((n) => n.key !== 'operations')
const pageTitle = computed(() => ({ overview: '经营概览', records: '交易明细', groups: '联动单', consign: '寄卖', afterSales: '售后登记', operations: '经营中心', settings: '系统设置' }[view.value]))
const pageSub = computed(() => ({
  overview: '实时掌握利润、成本与费用构成',
  records: '按交易时间排序 · 检索 / 筛选 / 批量管理',
  groups: '多买多卖挂同一个联单 · 看哪类商品利润高',
  consign: '寄卖代卖 + 垫钱代采 · 按人查账结算，不计入自己的利润成本',
  afterSales: '退款与退货登记 · 只记账不冲减利润，方便复盘退款率',
  operations: '数据体检、物流运费、服务费核销、对账单、库龄与智能定价',
  settings: '识别引擎、安全、备份与数据'
}[view.value]))

// 命令面板条目：页面跳转 + 常用动作 + 主题切换
const commands = computed(() => [
  { id: 'nav-overview', label: '经营概览', desc: '利润、成本与费用构成', icon: navItems[0].icon, hint: '页面', keywords: 'overview 首页 概览', run: () => switchView('overview') },
  { id: 'nav-records', label: '交易明细', desc: '检索 / 筛选 / 批量管理', icon: navItems[1].icon, hint: '页面', keywords: 'records 明细 记录 列表', run: () => switchView('records') },
  { id: 'nav-groups', label: '联动单', desc: '多买多卖挂同一联单', icon: navItems[2].icon, hint: '页面', keywords: 'groups 联单 联动', run: () => switchView('groups') },
  { id: 'nav-consign', label: '寄卖', desc: '寄卖 / 代采两本账，按人结算', icon: navItems[3].icon, hint: '页面', keywords: 'consign 寄卖 代卖 代采 垫付 归属 张三 李四', run: () => switchView('consign') },
  { id: 'nav-after-sales', label: '售后', desc: '退款 / 退货登记，不冲减利润', icon: navItems[4].icon, hint: '页面', keywords: 'after sales 售后 退款 退货 售后登记 退钱', run: () => switchView('afterSales') },
  { id: 'nav-operations', label: '经营中心', desc: '体检、物流、费用、对账、库龄与定价', icon: navItems[5].icon, hint: '页面', keywords: 'operations 经营 体检 物流 运费 服务费 对账 库龄 定价 补货 多店', run: () => switchView('operations') },
  { id: 'nav-settings', label: '系统设置', desc: '识别引擎、安全、备份与数据', icon: navItems[6].icon, hint: '页面', keywords: 'settings 设置 配置 备份', run: () => switchView('settings') },
  { id: 'add', label: '上传截图录入', desc: '新建一条买卖记录', icon: 'M12 5v14M5 12h14', hint: 'N', keywords: 'add new 新建 录入 上传', run: openAdd },
  { id: 'batch', label: '批量导入截图', desc: '一次识别多张订单截图', icon: 'M12 16V4M7 9l5-5 5 5M4 16v2a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2v-2', hint: '批量', keywords: 'batch 批量 多张 导入 截图', run: openBatch },
  { id: 'theme-light', label: '切换到浅色模式', desc: '固定使用浅色主题', icon: 'M12 4V2M12 22v-2M4 12H2M22 12h-2M5.6 5.6 4.2 4.2M19.8 19.8l-1.4-1.4M18.4 5.6l1.4-1.4M4.2 19.8l1.4-1.4M12 8a4 4 0 1 0 0 8 4 4 0 0 0 0-8z', hint: '主题', keywords: 'theme light 浅色 亮色', run: () => { themeMode.value = 'light' } },
  { id: 'theme-dark', label: '切换到深色模式', desc: '固定使用深色主题', icon: 'M21 12.8A9 9 0 1 1 11.2 3a7 7 0 0 0 9.8 9.8z', hint: '主题', keywords: 'theme dark 深色 夜间 暗色', run: () => { themeMode.value = 'dark' } },
  { id: 'theme-system', label: '跟随系统主题', desc: '随系统深浅色自动切换', icon: 'M4 4h16v12H4zM8 20h8M12 16v4', hint: '主题', keywords: 'theme system auto 系统 自动', run: () => { themeMode.value = 'system' } },
  { id: 'export', label: '导出数据', desc: '前往设置 → 数据导出 / 导入', icon: 'M12 3v12M7 10l5 5 5-5M5 21h14', hint: '设置', keywords: 'export csv json xlsx 导出 备份', run: () => switchView('settings') },
  { id: 'price-calc', label: '定价速算', desc: '按成本算售价，或按售价算利润', icon: 'M12 2v20M17 5H9.5a3.5 3.5 0 0 0 0 7h5a3.5 3.5 0 0 1 0 7H6', hint: '工具', keywords: 'price 定价 售价 利润 算价 计算 工具', run: () => { calcOpen.value = true } },
  { id: 'report', label: '生成周报 / 月报', desc: '一键整理可复制的经营小结', icon: 'M8 3H5a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2V5a2 2 0 0 0-2-2h-3M8 3v4M16 3v4M4 9h16M9 14l2 2 4-4', hint: '工具', keywords: 'report 周报 月报 报告 总结 复制 工具', run: () => { reportOpen.value = true } }
])

// setHash 使用 replaceState 更新地址栏页面标识，避免污染历史记录。
function setHash(h) { if (location.hash !== h) history.replaceState(null, '', h) }
// hashFor 返回页面名称对应的 URL 哈希。
function hashFor(v, add = false) { return '#' + v + (add ? '-add' : '') }
// onHash 响应地址栏变化并切换到对应页面或新增浮层。
function onHash() {
  const h = location.hash
  if (h.endsWith('-add')) { editing.value = null; showModal.value = true; return }
  showModal.value = false
  const v = hashView(h)
  if (v === view.value) return
  applyPendingChanges()
  scrollPos[view.value] = window.scrollY
  beginRouteProgress()
  view.value = v
  pendingScroll = scrollPos[v] || 0
  const loader = viewLoaders[v]
  if (loader) {
    loadChunk(v, loader).then(() => requestAnimationFrame(endRouteProgress)).catch(endRouteProgress)
  } else {
    nextTick(() => requestAnimationFrame(endRouteProgress))
  }
}
// 反馈队列：连续操作不再互相覆盖，最多同时保留 3 条；带撤销动作的提示停留更久
// 内容去重：同一动作常在组件内 emit 一次、父组件再提示一次（措辞略有差异）。
// 归一化后 1.2 秒内相同的文本只保留一条，避免面板内联消息与 Toast 双发刷屏。
const recentToasts = new Map()
// normalizeToastText 合并空白并限制提示文本长度，保持浮层布局稳定。
function normalizeToastText(text) {
  return String(text || '')
    .replace(/[\s，。、：:！!？?；;·—\-（）()【】\[\]「」]/g, '')
    .replace(/已成功|成功|完成|已/g, '')
    .slice(0, 40)
}
// notify 显示带类型和可选操作的提示条，并自动清理过期提示。
function notify(text, err = false, action = null, opts = {}) {
  const norm = normalizeToastText(text)
  const now = Date.now()
  // 带撤销动作的提示不去重：连续删除两条同名记录时，两条撤销入口都必须保留
  if (norm && !action) {
    for (const [key, ts] of recentToasts) if (now - ts > 1200) recentToasts.delete(key)
    if (recentToasts.has(norm)) return
    recentToasts.set(norm, now)
  }
  const id = ++toastSeq
  const ttl = action?.ttl || opts.ttl || (action ? 9000 : 3200)
  toasts.value.push({
    id, text, err, action, ttl, busy: false,
    tone: opts.tone || (err ? 'error' : 'success'),
    icon: opts.icon || null
  })
  // 队列溢出时优先淘汰「无撤销动作」的旧提示，避免把用户还没点完的撤销挤掉
  while (toasts.value.length > 3) {
    let idx = toasts.value.findIndex(t => !t.action)
    if (idx < 0) idx = 0
    const [removed] = toasts.value.splice(idx, 1)
    clearTimeout(removed?._timer)
  }
  setTimeout(() => removeToast(id), ttl)
}
// removeToast 按编号关闭提示条并清理其定时器。
function removeToast(id) {
  const i = toasts.value.findIndex(t => t.id === id)
  if (i >= 0) toasts.value.splice(i, 1)
}
// runToastAction 执行提示条按钮操作并关闭该提示。
async function runToastAction(t) {
  if (!t.action || t.busy) return
  t.busy = true
  try { await t.action.run() }
  catch (e) { notify('撤销失败：' + (e.message || '未知错误'), true) }
  finally { t.busy = false; removeToast(t.id) }
}
// bump 请求概览和各业务页面刷新数据。
function bump() { refreshKey.value++ }
// loadTodoCount 刷新侧栏待办角标数量。
async function loadTodoCount() {
  try { todoCount.value = Number((await api.todoCount()).unlinked) || 0 } catch (e) { todoCount.value = 0 }
}
watch(refreshKey, loadTodoCount)
// openAdd 打开新增记录浮层并重置编辑目标。
function openAdd(prefill = null, initialFile = null) {
  // @click="openAdd" 会把 MouseEvent 传进来，不能当成预填数据
  const pf = prefill && typeof prefill === 'object' && !(prefill instanceof Event) && 'sell_price' in prefill ? prefill : null
  editing.value = null
  calcPrefill.value = pf
  sharedFile.value = initialFile instanceof Blob ? initialFile : null
  showModal.value = true
  setHash(hashFor(view.value, true))
}
// openAddWithFile 打开新增记录浮层并预填待识别图片。
function openAddWithFile(file) {
  if (!(file instanceof Blob)) return
  openAdd(null, file)
  notify('截图已带入，正在识别…', false, null, { tone: 'info' })
}
// onPaste 从剪贴板图片或文本启动记录录入。
function onPaste(e) {
  if (!e.clipboardData || showModal.value) return
  const item = Array.from(e.clipboardData.items || []).find((x) => x.kind === 'file' && x.type.startsWith('image/'))
  if (!item) return
  const file = item.getAsFile()
  if (!file) return
  e.preventDefault()
  openAddWithFile(file)
}
// consumeSharedImage 读取系统分享或启动参数携带的图片。
async function consumeSharedImage() {
  if (!('caches' in window)) return
  try {
    const cache = await caches.open('xianyu-share-v1')
    const key = '/__xy-shared-image__'
    const res = await cache.match(key)
    if (!res) return
    const blob = await res.blob()
    await cache.delete(key)
    if (!blob.size) return
    const type = res.headers.get('X-Image-Type') || blob.type || 'image/png'
    const name = res.headers.get('X-Image-Name') || 'shared-order.png'
    openAddWithFile(new File([blob], name, { type }))
  } catch (e) { /* 分享目标不可用时静默，仍可粘贴或选择图片 */ }
}
// 定价速算「用这个价录入」：关掉工具，带着结果打开录入弹窗
function onCalcUse(data) { openAdd(data) }
// openEdit 载入指定记录并打开编辑浮层。
function openEdit(r) { viewOnly.value = false; editing.value = r; showModal.value = true }
// 联单里点订单：默认「查看」，要看腻了再点弹窗里的「编辑」。
// 和明细/联单页显式的编辑按钮区分开，避免手一滑就改到账。
function openViewRecord(r) { viewOnly.value = true; editing.value = r; showModal.value = true }
// 关闭时先让 Transition 走完离场动画，再清空编辑数据，避免淡出过程中表单闪成空白
function closeModal() { showModal.value = false; viewOnly.value = false; calcPrefill.value = null; sharedFile.value = null; setHash(hashFor(view.value)) }
// clearEditing 清空当前编辑目标及其临时状态。
function clearEditing() { editing.value = null }
// 统一键盘调度：确认框打开时不干预，Esc 交由 ConfirmHost 处理
function onGlobalKey(e) {
  if (e.key !== 'Escape') return
  if (currentConfirm.value) { settleConfirm(currentConfirm.value.id, false); return }
  if (showModal.value) closeModal()
}
// 快捷键：/ 聚焦搜索、n 新建；输入态与弹窗打开时不拦截
function onShortcut(e) {
  if (currentConfirm.value || showModal.value) return
  // Ctrl/⌘ + K：命令面板，输入态也允许唤出
  if ((e.ctrlKey || e.metaKey) && (e.key === 'k' || e.key === 'K')) {
    e.preventDefault()
    cmdOpen.value = true
    return
  }
  // 命令面板已打开时，不再把 / n 等快捷键透传到页面
  if (cmdOpen.value) return
  const tag = (e.target?.tagName || '').toLowerCase()
  if (tag === 'input' || tag === 'textarea' || tag === 'select' || e.target?.isContentEditable) return
  if (e.key === '/') {
    e.preventDefault()
    document.querySelector('.filter-main .search-wrap .input')?.focus()
  } else if (e.key === 'n' || e.key === 'N') {
    e.preventDefault(); openAdd()
  }
}
// 静态资源 build 更新由 SW 静默处理，不再弹「刷新页面」提示：
// 与每日版本检查的「发现新版本」重复，且两条提示的行动指引互相矛盾。
function onUpdate() { /* 静默 */ }
// onBatchDone 关闭批量导入浮层并刷新受影响的页面。
function onBatchDone(n) {
  // 不在这里关闭面板：用户还要看「成功 N 条 / 失败原因」的汇总，
  // 由面板上的「完成」按钮负责关闭。
  bump()
  if (n > 0) notify(`已批量导入 ${n} 条记录`)
}
// onSaved 关闭编辑浮层、定位新记录并刷新各页面数据。
function onSaved(info) {
  closeModal()
  // 保存后一律不定位：以前「新增」会把列表过滤成只剩刚存的那一条（顶上一个
  // 「已定位到指定记录」的横条），用户看不到别的单，还得手动点「显示全部」。
  // 现在只刷新列表，保持原来的筛选和位置。需要精确定位时走「最近记录」跳转。
  bump()
  if (info?.incomplete?.length) {
    const savedShop = activeShopId.value
    const action = info.id ? { label: '查看该记录', run: () => {
      if (activeShopId.value === savedShop) gotoRecord(info.id)
      else notify('请切回保存记录时的店铺查看', false, null, { tone: 'info' })
    } } : null
    notify(`记录已保存，但${info.incomplete.join('、')}失败。不用重复录入，可到明细补传截图或关联联单。`, false, action, { tone: 'warn', ttl: 9000 })
  } else if (info?.merged) notify(`已自动合并到同名商品「${info.product}」`)
  else if (info?.autoGroup) notify(`已保存，并自动生成联单「${info.product}」`)
  else notify(info?.editing ? '已保存修改' : '已保存')
}
// 记住每个视图的滚动位置，切回来时恢复；首次进入回到顶部。
// 恢复时机放在入场动画结束后（onPageEntered）；此处再短轮询，
// 兜住数据异步加载导致的高度变化，避免 scrollTo 被截断。
function applyScroll(target) {
  let tries = 0
  // tick 每秒更新同步恢复倒计时。
  const tick = () => {
    window.scrollTo(0, target)
    if (Math.abs(window.scrollY - target) <= 2 || ++tries >= 10) return
    setTimeout(tick, 90)
  }
  tick()
}
// switchView 切换主页面并同步 URL 哈希。
function switchView(v) {
  if (v === view.value) return
  // 换页时先应用攒下的变更：新页面本来就该显示最新数据
  applyPendingChanges()
  scrollPos[view.value] = window.scrollY
  beginRouteProgress()
  view.value = v
  setHash(hashFor(v))
  pendingScroll = scrollPos[v] || 0
  // 分包请求与懒加载组件共用同一份缓存，这里只是借它的完成时机收尾进度条
  const loader = viewLoaders[v]
  if (loader) {
    loadChunk(v, loader).then(() => requestAnimationFrame(endRouteProgress)).catch(endRouteProgress)
  } else {
    nextTick(() => requestAnimationFrame(endRouteProgress))
  }
}
// gotoConsign 打开寄卖页并可预选指定归属人。
function gotoConsign(source) {
  consignTab.value = source === '代采' || source === '代买' ? 'buy' : 'sell'
  consignFocusNonce.value++
  switchView('consign')
}
// gotoOperations 打开经营中心的指定页签。
function gotoOperations(tab = 'health') {
  operationsTab.value = tab || 'health'
  switchView('operations')
}
// gotoSettings 打开设置页并可定位到指定分组。
function gotoSettings(panel = '') {
  settingsFocusPanel.value = panel || ''
  settingsFocusNonce.value++
  switchView('settings')
}
// 旧页面在入场动画结束后才挂载、高度才稳定，此时恢复滚动位置；
// applyScroll 内部再短轮询，兜住数据异步加载导致的高度变化。
// 现在没有 Transition 的 after-enter 钩子，改为视图切换后 nextTick 触发。
function onPageEntered() {
  if (pendingScroll == null) return
  const target = pendingScroll
  pendingScroll = null
  applyScroll(target)
}
watch(view, () => { nextTick(() => requestAnimationFrame(onPageEntered)) })
// gotoGroup 打开指定联单的详情。
function gotoGroup(id) { focusGroupId.value = id; switchView('groups') }
// 首页「最近记录」点商品名：跳到明细并把那条记录高亮闪电一下
// 首页「商品利润排行」点某一行：跳到明细并按该商品过滤。
// 传 { name, norm } 两个值：name 用于搜索框回显，norm 用于精确定位整组（同名不同写法）。
function gotoProduct(p) {
  const name = typeof p === 'string' ? p : (p && p.name) || ''
  const norm = typeof p === 'string' ? '' : (p && p.norm) || ''
  if (!name) return
  focusQuery.value = name
  focusNorm.value = norm
  focusType.value = ''
  focusNonce.value++
  switchView('records')
}
// 跳到明细并带一个预设筛选（首页「经营建议」用），例如只看未挂成本的卖单
function gotoRecords(preset) {
  focusQuery.value = ''
  focusNorm.value = ''
  focusType.value = (preset && preset.type) || ''
  focusNonce.value++
  switchView('records')
}
// gotoRecord 在明细页定位并高亮指定记录。
function gotoRecord(id) {
  if (!id) return
  highlightId.value = id
  switchView('records')
}
// goSettingsFromModal 关闭当前录入浮层并跳转到相关设置分组。
function goSettingsFromModal() {
  closeModal(); switchView('settings')
  notify('可在「识别引擎」中切换，然后重新上传截图')
}
</script>

<template>
  <div v-if="authChecking" class="auth-loading">
    <span class="brand-mark">鱼</span>
    <span class="spin"></span>
    <span class="muted">{{ slowBoot ? '服务器没有响应' : '正在加载…' }}</span>
    <button v-if="slowBoot" class="btn btn-sm" @click="hardReload">刷新重试</button>
  </div>
  <LoginView v-else-if="needLogin" @success="onLoginSuccess" />
  <div v-else class="app-shell" :class="{ 'install-on': showInstall }">
    <!-- 切页进度条与新记录胶囊都贴在顶栏下方，用 fixed 定位，不占布局高度 -->
    <div v-if="routeBar.active" class="route-bar" :style="{ width: routeBar.pct + '%' }" aria-hidden="true"></div>
    <button v-if="pendingChanges" type="button" class="new-pill" @click="jumpToNewRecords"
            :aria-label="`有 ${pendingChanges} 条新记录，点击回到顶部查看`">
      <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round"><line x1="12" y1="19" x2="12" y2="5"/><polyline points="6 11 12 5 18 11"/></svg>
      <span>{{ pendingChanges > 9 ? '9+' : pendingChanges }} 条新记录</span>
    </button>
    <!-- 桌面侧边栏 -->
    <aside class="sidebar">
      <div class="side-brand">
        <span class="brand-mark">鱼</span>
        <span class="side-brand-text"><b>闲鱼售卖统计</b></span>
      </div>
      <nav class="side-nav">
        <button v-for="n in navItems" :key="n.key" :class="{ active: view === n.key }" :aria-current="view === n.key ? 'page' : undefined"
                @mouseenter="prefetchView(n.key)" @focus="prefetchView(n.key)" @click="switchView(n.key)">
          <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path :d="n.icon" /></svg>
          <span>{{ n.label }}</span>
        </button>
      </nav>
      <div class="side-foot">
        <button class="side-add" @mouseenter="prefetchPanel('recordModal')" @focus="prefetchPanel('recordModal')" @click="openAdd">
          <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round"><line x1="12" y1="5" x2="12" y2="19"/><line x1="5" y1="12" x2="19" y2="12"/></svg>
          上传截图录入
        </button>
        <button v-if="authEnabled" class="side-logout" @click="doLogout">
          <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4"/><polyline points="16 17 21 12 16 7"/><line x1="21" y1="12" x2="9" y2="12"/></svg>
          <span>退出登录</span>
        </button>
      </div>
    </aside>

    <!-- 主内容 -->
    <main class="main">
      <header class="topbar" :class="{ scrolled }">
        <div class="topbar-mobile-brand"><span class="brand-mark sm">鱼</span></div>
        <div class="topbar-titles">
          <h1>{{ pageTitle }}</h1>
          <p class="muted">{{ pageSub }}</p>
        </div>
        <div class="topbar-actions">
          <button v-if="shops.length > 1 && globalSession" class="scope-pill" :class="{ on: allShopsMode }"
                  :title="allShopsMode ? '当前查看全部店铺合计，点击切回单店' : '当前只看这家店，点击切换为全部店铺合计'"
                  @click="allShopsMode = !allShopsMode">
            {{ allShopsMode ? '全部店铺' : '当前店铺' }}
          </button>
          <ShopSwitcher @notify="notify" />
          <span class="presence" :class="{ live: connected }"
                :title="connected ? `实时同步已连接 · ${online} 个客户端在线` : '实时同步未连接，正在自动重连…'">
            <i class="presence-dot" aria-hidden="true"></i>
            <span class="presence-text">{{ connected ? (online > 1 ? `${online} 人在线` : '实时同步') : '离线' }}</span>
          </span>
          <button class="gf-presence" :class="{ bad: gfBad, on: gfStatus.order_api_valid }"
                  :title="gfTip" @click="openGfPanel(gfBad)" :aria-label="gfAriaLabel">
            <i class="gf-presence-dot" aria-hidden="true"></i>
            <span class="gf-presence-text">{{ gfText }}</span>
          </button>
          <button class="topbar-ops" :class="{ active: view === 'operations' }" @click="switchView('operations')" aria-label="打开经营中心" title="经营中心">
            <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M4 20V10M10 20V4M16 20v-7M22 20H2"/></svg>
            <span>经营</span>
          </button>
          <button class="topbar-cmd" @mouseenter="prefetchPanel('commandPalette')" @focus="prefetchPanel('commandPalette')" @click="cmdOpen = true" title="命令面板 (Ctrl / ⌘ + K)" aria-label="打开命令面板，⌘K">
            <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="11" cy="11" r="7"/><line x1="16.5" y1="16.5" x2="21" y2="21"/></svg>
            <kbd>⌘K</kbd>
          </button>
          <button class="btn btn-primary topbar-add" @mouseenter="prefetchPanel('recordModal')" @focus="prefetchPanel('recordModal')" @click="openAdd">
            <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round"><line x1="12" y1="5" x2="12" y2="19"/><line x1="5" y1="12" x2="19" y2="12"/></svg>
            <span>上传截图</span>
          </button>
        </div>
      </header>

      <Transition name="syncbar">
        <div v-if="syncState !== 'ok'" class="sync-bar" :class="syncState" role="status" aria-live="polite">
          <span class="sync-ico" aria-hidden="true">
            <svg v-if="syncState === 'down'" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><path d="M2 8.8a15 15 0 0 1 20 0"/><path d="M5.5 12.5a10 10 0 0 1 13 0"/><path d="M9 16.2a5 5 0 0 1 6 0"/><line x1="3" y1="3" x2="21" y2="21"/></svg>
            <svg v-else width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round"><path d="M2 8.8a15 15 0 0 1 20 0"/><path d="M5.5 12.5a10 10 0 0 1 13 0"/><path d="M9 16.2a5 5 0 0 1 6 0"/><line x1="12" y1="20" x2="12.01" y2="20"/></svg>
          </span>
          <span class="sync-text">{{ syncState === 'down' ? '实时同步已断开，正在重连…' : '已重新连接' }}</span>
          <span v-if="syncState === 'down'" class="sync-hint">这期间的改动不会自动刷新，恢复后会补上</span>
        </div>
      </Transition>

      <div class="main-body">
        <!-- 不做 leave/enter 排队：切视图（含切店重建）时 DOM 立即替换，
             入场动画交给 .page 的 CSS animation 重放。
             旧写法用 <Transition mode="out-in">，只要 leave 的 transitionend
             因页面切到后台等原因丢失，新视图就永远等不到插入时机，整页空白。 -->
        <!-- 保留缓存：切回某个页面时先用上次的内容渲染，再后台静默刷新。
             以前每次切页都重新挂载 → 先出整页骨架再等接口，看起来「一直在加载」。 -->
        <KeepAlive :max="7">
          <Overview v-if="view === 'overview'" :key="'ov-' + activeShopId" :refreshKey="refreshKey" @add="openAdd" @goto-records="gotoRecords" @goto-record="gotoRecord" @goto-product="gotoProduct" @goto-settings="switchView('settings')" @goto-calc="calcOpen = true" @goto-report="reportOpen = true" @notify="notify" />
          <Records v-else-if="view === 'records'" :key="'rc-' + activeShopId" :refreshKey="refreshKey" :highlightId="highlightId" :focusQuery="focusQuery" :focusNorm="focusNorm" :focusType="focusType" :focusNonce="focusNonce" @add="openAdd" @edit="openEdit" @refresh="bump" @notify="notify" @goto-group="gotoGroup" @goto-consign="gotoConsign" @batch="openBatch" />
          <Groups v-else-if="view === 'groups'" :key="'gp-' + activeShopId" :refreshKey="refreshKey" :focusGroupId="focusGroupId" @notify="notify" @edit="openEdit" @view="openViewRecord" @focused="focusGroupId = null" @goto-settings="gotoSettings" />
          <AfterSales v-else-if="view === 'afterSales'" :key="'as-' + activeShopId" :refreshKey="refreshKey" @notify="notify" />
          <Consign v-else-if="view === 'consign'" :key="'cs-' + activeShopId" :refreshKey="refreshKey" :initialTab="consignTab" :focusNonce="consignFocusNonce" @notify="notify" />
          <Operations v-else-if="view === 'operations'" :key="'op-' + activeShopId" :refreshKey="refreshKey" :globalAdmin="globalSession" :initialTab="operationsTab" @notify="notify" @refresh="bump" @goto-records="gotoRecords" @goto-record="gotoRecord" @goto-group="gotoGroup" @goto-consign="gotoConsign" @goto-settings="gotoSettings" @use-price="openAdd" />
          <Settings v-else :key="'st-' + activeShopId" :refreshKey="refreshKey" :focusPanel="settingsFocusPanel" :focusNonce="settingsFocusNonce" @notify="notify" @refresh="bump" @open-report="reportOpen = true" @goto-operations="gotoOperations" />
        </KeepAlive>
        <SiteFooter />
      </div>
    </main>

    <!-- 下拉刷新指示器 -->
    <div class="pull-hint" :class="{ show: pullDist >= 10, busy: pullBusy }" :style="{ '--pull': pullDist + 'px' }" aria-hidden="true">
      <span v-if="pullBusy" class="spin"></span>
      <svg v-else class="pull-arrow" width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 5v14"/><path d="M6 13l6 6 6-6"/></svg>
    </div>

    <Transition name="to-top">
      <button v-if="showToTop" class="to-top" @click="toTop" aria-label="回到顶部" title="回到顶部">
        <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round"><path d="M12 19V5"/><path d="M6 11l6-6 6 6"/></svg>
      </button>
    </Transition>

    <!-- 手机底部导航 -->
    <nav class="tabbar" :class="{ 'is-input-focus': inputFocused }">
      <button v-for="n in mobileNavItems" :key="n.key" :class="{ active: view === n.key }" :aria-current="view === n.key ? 'page' : undefined"
              @touchstart.passive="prefetchView(n.key)" @focus="prefetchView(n.key)" @click="switchView(n.key)">
        <span class="tab-ico">
          <svg width="21" height="21" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path :d="n.icon" /></svg>
          <i v-if="n.key === 'records' && todoCount > 0" class="tab-badge" :title="todoCount + ' 单未挂成本'">{{ todoCount > 99 ? '99+' : todoCount }}</i>
        </span>
        <span>{{ n.label }}</span>
      </button>
      <button class="tab-fab" @touchstart.passive="prefetchPanel('recordModal')" @focus="prefetchPanel('recordModal')" @click="openAdd" aria-label="上传截图录入">
        <svg width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.6" stroke-linecap="round"><line x1="12" y1="5" x2="12" y2="19"/><line x1="5" y1="12" x2="19" y2="12"/></svg>
      </button>
    </nav>

    <Transition name="install">
      <div v-if="showInstall" class="install-bar" role="dialog" aria-label="安装应用">
        <span class="install-ico" aria-hidden="true">
          <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="5" y="2" width="14" height="20" rx="3"/><line x1="12" y1="18" x2="12.01" y2="18"/></svg>
        </span>
        <div class="install-text"><b>安装到桌面</b><small>像 App 一样打开，离线也能用</small></div>
        <button class="btn btn-sm btn-primary" @click="doInstall">安装</button>
        <button class="btn btn-sm btn-quiet" @click="dismissInstall">本次不提示</button>
      </div>
    </Transition>

    <Transition name="modal" @after-leave="clearEditing">
      <RecordModal v-if="showModal" :record="editing" :viewOnly="viewOnly" :prefill="calcPrefill" :initialFile="sharedFile" @close="closeModal" @saved="onSaved" @open-settings="goSettingsFromModal" />
    </Transition>
    <Transition name="modal">
      <component :is="BatchImportComp" v-if="batchOpen && BatchImportComp"
                 @close="batchOpen = false" @done="onBatchDone" />
    </Transition>
    <!-- toast 也传送到 body：版本窗口等同级弹层会抬高到 body 根层，
         留在 app-shell 的层叠上下文内会被遮住。 -->
    <Teleport to="body">
      <TransitionGroup name="toast" tag="div" class="toast-stack" role="status" aria-live="polite">
        <div v-for="t in toasts" :key="t.id" class="toast" :class="{ err: t.err, warn: t.tone === 'warn', info: t.tone === 'info' }" :style="{ '--toast-ttl': t.ttl + 'ms' }">
          <span class="toast-ico" aria-hidden="true">
            <svg v-if="t.err" width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.6" stroke-linecap="round"><line x1="12" y1="7" x2="12" y2="13"/><line x1="12" y1="17" x2="12.01" y2="17"/></svg>
            <svg v-else-if="t.tone === 'warn'" width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round"><path d="M10.3 3.6 1.8 18a2 2 0 0 0 1.7 3h17a2 2 0 0 0 1.7-3L13.7 3.6a2 2 0 0 0-3.4 0z"/><line x1="12" y1="9" x2="12" y2="13"/><line x1="12" y1="17" x2="12.01" y2="17"/></svg>
            <svg v-else-if="t.tone === 'info'" width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round"><circle cx="12" cy="12" r="9"/><line x1="12" y1="11" x2="12" y2="16"/><line x1="12" y1="8" x2="12.01" y2="8"/></svg>
            <svg v-else width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.6" stroke-linecap="round" stroke-linejoin="round"><path d="M5 12l4.5 4.5L19 7"/></svg>
          </span>
          <span class="toast-text">{{ t.text }}</span>
          <button v-if="t.action" class="toast-action" :disabled="t.busy" @click="runToastAction(t)">
            <svg v-if="t.action.icon === 'undo'" width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round"><path d="M9 14 4 9l5-5"/><path d="M4 9h11a5 5 0 0 1 0 10h-3"/></svg>
            {{ t.busy ? '处理中…' : t.action.label }}
          </button>
          <span class="toast-bar" aria-hidden="true"></span>
        </div>
      </TransitionGroup>
    </Teleport>
    <CommandPalette :open="cmdOpen" :commands="commands" @close="cmdOpen = false" @run="(c) => c.run()" />
    <PriceCalc :open="calcOpen" @close="calcOpen = false" @use="onCalcUse" />
    <ReportPanel :open="reportOpen" @close="reportOpen = false" />
    <ConfirmHost />
    <UpdateProgressDialog v-if="updateProgressState.open" :initial="updateProgressState.initial" @close="closeUpdateProgress" />
  </div>
</template>
