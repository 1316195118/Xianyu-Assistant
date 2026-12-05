import { createApp } from 'vue'
import App from './App.vue'
import './style.css'
import './design-system.css'
import './desktop.css'
import './theme'
import { initInteractions } from './interactions'
import { applyPageMeta, publicPageForPath } from './seo'
import { syncPrefs, hasPrefCache } from './clientState'
import { installFocusTrap } from './focusTrap'

const publicLoaders = {
  about: () => import('./pages/AboutPage.vue'),
  privacy: () => import('./pages/PrivacyPage.vue'),
  terms: () => import('./pages/TermsPage.vue'),
  notFound: () => import('./pages/NotFoundPage.vue')
}

// mountPage 先装交互与焦点陷阱，再按公开页或主界面挂载应用。
async function mountPage() {
  initInteractions()
  // 所有弹层共用一份 Tab 焦点陷阱（组件自己的处理优先，见 focusTrap.js）
  installFocusTrap()
  const page = publicPageForPath(location.pathname)
  if (publicLoaders[page]) {
    applyPageMeta(page, { canonicalPath: location.pathname })
    const component = (await publicLoaders[page]()).default
    createApp(component).mount('#app')
    return
  }
  // 界面偏好以服务端为准、本地只是缓存。这台设备还没有缓存时（首访 / 清过数据 / 换设备）
  // 先等一次同步再挂载，免得首屏按默认排序渲染、下一帧才跳成上次的样子。
  // 有缓存时直接用它，不等网络——热启动的首屏延迟不受影响。
  // 最多等 1.5 秒：网络半断时不能让「取偏好」把整个首屏卡住，超时就先用默认值渲染。
  if (!hasPrefCache()) {
    try {
      await Promise.race([syncPrefs(), new Promise((r) => setTimeout(r, 1500))])
    } catch (e) { /* 离线：用默认值，不影响记账 */ }
  }
  createApp(App).mount('#app')
  prefetchRouteChunks()
}

// 空闲时把各页签的分包提前取回来（走缓存，不占首屏）。
// 部署新版后如果断网，没访问过的页签分包本来会缺，点进去就是空白；
// 提前预热后，离线切页签也能正常打开。
function prefetchRouteChunks() {
  const conn = navigator.connection || {}
  if (conn.saveData) return
  // load 加载当前视图所需的数据并更新页面状态。
  const load = () => {
    import('./views/Records.vue').catch(() => {})
    import('./views/Groups.vue').catch(() => {})
    import('./views/Consign.vue').catch(() => {})
    import('./views/Operations.vue').catch(() => {})
    import('./views/Settings.vue').catch(() => {})
  }
  if ('requestIdleCallback' in window) requestIdleCallback(load, { timeout: 5000 })
  else setTimeout(load, 2500)
}

mountPage().catch((error) => {
  console.error('页面加载失败', error)
  document.getElementById('app').textContent = '页面加载失败，请刷新后重试。'
})

// 部署新版后，浏览器里还开着的旧页面引用的分包文件名已被清理，
// 点进「明细 / 联单 / 设置」时动态 import 会 404，页面就停在那里出不来。
// Vite 对这种情况会派发 preloadError，这里整页重载一次即可自愈；
// 用 sessionStorage 做 60 秒限流，避免网络异常时反复刷新成死循环。
window.addEventListener('vite:preloadError', (e) => {
  if (e && e.preventDefault) e.preventDefault()
  try {
    const KEY = 'xy-preload-reload-at'
    const last = Number(sessionStorage.getItem(KEY) || 0)
    if (last && Date.now() - last < 60000) {
      // 一分钟内第二次：说明单纯刷新解决不了（断网 / 缓存残缺），
      // 交给启动守护给用户「清除缓存并重试」的出口，别在原地反复刷。
      if (window.__xyBootFail) window.__xyBootFail(true)
      return
    }
    sessionStorage.setItem(KEY, String(Date.now()))
  } catch (err) { /* 隐私模式：不做限流，直接重载一次 */ }
  location.reload()
})

// Service Worker：离线兜底 + 静态资源更新检测（失败静默降级）
// 注意：SW 检测的是前端 build 变化，与 Release 版本更新是同一件事。
// 更新提示统一由「每日后台检查」负责（带「查看更新」按钮），这里只做检测、不弹 toast，
// 避免同一版本被「刷新页面」+「前往设置」重复打扰。
if ('serviceWorker' in navigator) {
  window.addEventListener('load', () => {
    // 带构建号的脚本 URL：内容一变浏览器就装新 SW，由它整包预缓存新壳。
    // URL 不变则沿用现有注册，不会每次加载都重装。
    const pageBuild = document.querySelector('meta[name="xy-build"]')?.getAttribute('content') || ''
    const swUrl = pageBuild ? '/sw.js?v=' + encodeURIComponent(pageBuild) : '/sw.js'
    navigator.serviceWorker.register(swUrl).then((reg) => {
      navigator.serviceWorker.addEventListener('message', (e) => {
        if (e.data && e.data.type === 'UPDATE_AVAILABLE') {
          // 静默：SW 已自行更新缓存；用户提示交给每日检查与设置页版本面板
        }
      })
      setTimeout(() => {
        reg.active && reg.active.postMessage({ type: 'CHECK_UPDATE', build: pageBuild })
      }, 3000)
    }).catch(() => {})
  })
}
