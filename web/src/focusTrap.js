/**
 * 全局弹层焦点陷阱。
 *
 * 以前只有录单弹窗和寄卖抽屉自己做了 Tab 循环，设置抽屉、联单详情、
 * 命令面板等弹层打开后，按 Tab 会跑到遮罩背后的页面上——键盘和读屏用户
 * 会「点」到看不见的按钮。
 *
 * 这里用一份全局监听覆盖所有遮罩类：找当前最上层的可见弹层，把 Tab /
 * Shift+Tab 限制在它内部。组件自己已经处理过的（preventDefault）不重复接管。
 */
const DIALOG_SELECTOR = [
  '.iv-mask', '.confirm-mask', '.modal-mask', '.gd-mask',
  '.gp-mask', '.ali-mask', '.cp-mask', '.cmd-mask'
].join(',')

const FOCUSABLE = [
  'a[href]', 'button:not([disabled])', 'input:not([disabled])',
  'select:not([disabled])', 'textarea:not([disabled])', 'summary', '[tabindex]:not([tabindex="-1"])'
].join(',')

function isVisible(el) {
  if (!el || el.hidden) return false
  const st = getComputedStyle(el)
  if (st.display === 'none' || st.visibility === 'hidden') return false
  return el.getClientRects().length > 0
}

function dialogs() {
  return [...document.querySelectorAll(DIALOG_SELECTOR)].filter(isVisible)
}

// 最上层：比较计算后的 z-index，相同则取 DOM 里靠后的（Teleport 后挂的在上）
function topDialog(list) {
  let best = null
  let bestZ = -Infinity
  for (const el of list) {
    const z = parseInt(getComputedStyle(el).zIndex, 10)
    const zi = Number.isFinite(z) ? z : 0
    if (zi >= bestZ) { bestZ = zi; best = el }
  }
  return best
}

// focusables 列出弹层内可 Tab 的元素，排除隐藏与折叠内容。
function focusables(root) {
  return [...root.querySelectorAll(FOCUSABLE)].filter(el => {
    // 不能只看 el.tabIndex：<summary> 浏览器默认可聚焦，但属性读出来是 -1，
    // 之前就是把它漏掉，Tab 从「网络代理」那行跳到遮罩背后的导航了。
    if (el.getAttribute('tabindex') === '-1') return false
    // 折叠的 <details> 里的内容浏览器根本不会 Tab 到，但无头 Chrome 里
    // getClientRects() 仍可能非空；不排除它们会让 summary 误判成「不是末位」。
    const folded = el.closest('details:not([open])')
    if (folded && el.tagName !== 'SUMMARY') return false
    return isVisible(el)
  })
}

// onKeydown 处理键盘按下事件。
function onKeydown(e) {
  if (e.key !== 'Tab' || e.defaultPrevented) return
  const panel = topDialog(dialogs())
  if (!panel) return
  const nodes = focusables(panel)
  if (!nodes.length) {
    // 弹层里没有可聚焦元素：把焦点留在弹层面板内，别让 Tab 跑出去
    e.preventDefault()
    return
  }
  const first = nodes[0]
  const last = nodes[nodes.length - 1]
  const active = document.activeElement
  const inside = panel.contains(active)
  if (e.shiftKey) {
    if (!inside || active === first) { e.preventDefault(); last.focus() }
  } else if (!inside || active === last) {
    e.preventDefault()
    first.focus()
  }
}

let installed = false
// installFocusTrap 全局只装一次 Tab 焦点陷阱。
export function installFocusTrap() {
  if (installed) return
  installed = true
  document.addEventListener('keydown', onKeydown)
}
