/**
 * 桌面端轻量指针交互（鱼助手）
 *
 * 只做三件事，全部为「视觉层」，不改 DOM 结构 / 布局 / 业务规则：
 *   1) 指针响应背景：把鼠标位置写进 --mx / --my，主画布极光光晕缓慢跟随；
 *   2) 光标聚光灯：一个 fixed 柔光斑跟随鼠标，仅在卡片上方浮现；
 *   3) 点击涟漪：按钮 / 芯片 / 导航项点击处生成一圈扩散涟漪。
 *
 * 边界：
 *   - 仅 pointer:fine 设备（鼠标 / 触控板）启用，触屏手机完全不跑；
 *   - 尊重系统「减少动态效果」与项目 data-motion=reduce；
 *   - rAF 节流，无定时器轮询；所有监听 passive，不阻塞滚动；
 *   - 页面切换 / 弹窗开合靠事件委托 + 全局光斑，无需重新绑定。
 */

const FINE = typeof window !== 'undefined' && typeof window.matchMedia === 'function'
  ? window.matchMedia('(pointer: fine) and (hover: hover)')
  : null

function reduced() {
  return (typeof document !== 'undefined' &&
    document.documentElement.getAttribute('data-motion') === 'reduce') ||
    (typeof window !== 'undefined' && typeof window.matchMedia === 'function' &&
      window.matchMedia('(prefers-reduced-motion: reduce)').matches)
}

let started = false

// initInteractions 初始化光标聚光等指针交互，触屏与减少动效时跳过。
export function initInteractions() {
  if (started || !FINE || !FINE.matches || reduced()) return
  started = true

  const root = document.documentElement
  let spot = null
  let tx = -999, ty = -999, cx = -999, cy = -999
  let frame = 0

  function ensureSpot() {
    if (spot) return spot
    spot = document.createElement('div')
    spot.className = 'cursor-spotlight'
    spot.setAttribute('aria-hidden', 'true')
    document.body.appendChild(spot)
    return spot
  }

  // 缓存主区元素与其矩形：pointermove 是高频事件，事件回调里读布局会触发强制同步布局。
  // 矩形只在窗口尺寸变化时重算（滚动不影响视口相对坐标）。
  let mainEl = null
  let mainRect = null
  function measureMain() {
    mainEl = document.querySelector('.main')
    mainRect = mainEl ? mainEl.getBoundingClientRect() : null
  }
  measureMain()
  window.addEventListener('resize', measureMain, { passive: true })

  let lastOverCard = false
  // tick 推进对应状态或数据。
  function tick() {
    frame = 0
    // 缓动跟随：光斑略滞后于指针，观感更柔和
    cx += (tx - cx) * 0.18
    cy += (ty - cy) * 0.18
    if (spot) {
      spot.style.transform = `translate3d(${cx - 170}px, ${cy - 170}px, 0)`
      spot.classList.toggle('is-on', lastOverCard)
    }
    // 布局读取集中在 rAF 内：背景响应相对主区中心的偏移比例（±1）
    if (mainRect && mainRect.width > 0 && mainRect.height > 0) {
      const nx = Math.max(-1, Math.min(1, (tx - (mainRect.left + mainRect.width / 2)) / (mainRect.width / 2)))
      const ny = Math.max(-1, Math.min(1, (ty - (mainRect.top + mainRect.height / 2)) / (mainRect.height / 2)))
      root.style.setProperty('--pointer-x', nx.toFixed(3))
      root.style.setProperty('--pointer-y', ny.toFixed(3))
    }
    if (Math.abs(tx - cx) > 0.5 || Math.abs(ty - cy) > 0.5) schedule()
  }

  // schedule 安排对应状态或数据。
  function schedule() {
    if (!frame) frame = requestAnimationFrame(tick)
  }

  document.addEventListener('pointermove', (e) => {
    if (e.pointerType !== 'mouse' && e.pointerType !== 'pen') return
    tx = e.clientX
    ty = e.clientY
    // 事件回调只做轻量记录；昂贵的 getBoundingClientRect 已移到 rAF 内（仅 resize 时重算）
    lastOverCard = !!(e.target instanceof Element && e.target.closest(
      '.card, .kpi-card, .hero-card, .panel, .sum-card, .engine-card, .settings-entry, .group-card'
    ))
    if (!spot) ensureSpot()
    schedule()
  }, { passive: true })

  document.addEventListener('pointerleave', () => {
    if (spot) spot.classList.remove('is-on')
  }, { passive: true })

  // 点击涟漪：事件委托，覆盖动态渲染的按钮
  document.addEventListener('pointerdown', (e) => {
    if (e.button !== 0) return
    const target = e.target instanceof Element
      ? e.target.closest('.btn, .btn-primary, .chip, .side-nav button, .side-add, .tab-fab')
      : null
    if (!target || target.disabled) return

    const rect = target.getBoundingClientRect()
    const size = Math.max(rect.width, rect.height) * 2.2
    const ripple = document.createElement('span')
    ripple.className = 'tap-ripple'
    ripple.style.width = ripple.style.height = `${size}px`
    ripple.style.left = `${e.clientX - rect.left - size / 2}px`
    ripple.style.top = `${e.clientY - rect.top - size / 2}px`
    target.appendChild(ripple)
    ripple.addEventListener('animationend', () => ripple.remove(), { once: true })
    // 兜底：动画被打断（如按钮重渲染）也能清理
    setTimeout(() => ripple.remove(), 900)
  }, { passive: true })
}
