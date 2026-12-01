/* 启动守护：独立于 Vue 与任何分包，只要 HTML 能打开它就能跑。
 *
 * 解决的问题：入口 JS 404 / 被缓存顶掉 / 弱网卡死时，#app 一直是空的，
 * 用户只看到一片白，既不知道发生了什么，也没有重试入口。
 *
 * 做法：
 *   - 9 秒后 #app 仍没有任何子节点 → 弹出兜底面板（重新加载 / 清除缓存并重试）；
 *   - 入口 <script> 报错时提前判定，不必等满 9 秒；
 *   - 应用一旦挂载出内容，自动撤掉面板，慢网络下不会盖住正常界面。
 *
 * 由 index.html 以普通 <script> 引入（CSP 只允许同源外部脚本，不能内联）。
 */
(function () {
  var shown = false
  var panel = null

  function appReady() {
    var app = document.getElementById('app')
    return !!(app && app.childElementCount > 0)
  }

  function buildPanel() {
    if (panel) return panel
    panel = document.createElement('div')
    panel.id = 'xy-boot-fallback'
    panel.setAttribute('role', 'alert')
    panel.innerHTML =
      '<div class="xy-bf-card">' +
      '  <div class="xy-bf-ico">鱼</div>' +
      '  <h1>页面没能加载出来</h1>' +
      '  <p>通常是网络抖动或浏览器缓存了旧版本。先点「重新加载」；如果还是空白，就清除缓存再试——数据都存在服务器上，不会丢。</p>' +
      '  <div class="xy-bf-actions">' +
      '    <button type="button" class="xy-bf-primary" id="xy-bf-reload">重新加载</button>' +
      '    <button type="button" class="xy-bf-ghost" id="xy-bf-reset">清除缓存并重试</button>' +
      '  </div>' +
      '</div>'
    var style = document.createElement('style')
    style.textContent =
      '#xy-boot-fallback{position:fixed;inset:0;z-index:2147483000;display:flex;align-items:center;justify-content:center;' +
      'padding:22px;background:#f4f5f7;color:#1f2329;font-family:-apple-system,BlinkMacSystemFont,"Segoe UI","PingFang SC","Microsoft YaHei",sans-serif}' +
      '#xy-boot-fallback .xy-bf-card{width:min(420px,100%);background:#fff;border:1px solid #e9ebef;border-radius:18px;' +
      'padding:26px 22px;text-align:center;box-shadow:0 12px 40px rgba(20,26,40,.12)}' +
      '#xy-boot-fallback .xy-bf-ico{width:44px;height:44px;margin:0 auto 12px;border-radius:13px;display:grid;place-items:center;' +
      'background:linear-gradient(135deg,#8f7dff,#6d5bf5);color:#fff;font-weight:800;font-size:20px}' +
      '#xy-boot-fallback h1{margin:0 0 8px;font-size:18px;font-weight:750}' +
      '#xy-boot-fallback p{margin:0 0 18px;font-size:13.5px;line-height:1.7;color:#5f6672;text-align:left}' +
      '#xy-boot-fallback .xy-bf-actions{display:flex;flex-direction:column;gap:9px}' +
      '#xy-boot-fallback button{font:inherit;font-size:14px;font-weight:650;border-radius:12px;padding:11px 14px;cursor:pointer}' +
      '#xy-boot-fallback .xy-bf-primary{border:0;background:#6d5bf5;color:#fff}' +
      '#xy-boot-fallback .xy-bf-ghost{border:1px solid #dfe2e8;background:#fff;color:#3c434d}' +
      '@media (prefers-color-scheme:dark){' +
      '#xy-boot-fallback{background:#12161c;color:#e9edf4}' +
      '#xy-boot-fallback .xy-bf-card{background:#1c222b;border-color:#2b3441;box-shadow:0 12px 40px rgba(0,0,0,.5)}' +
      '#xy-boot-fallback p{color:#aab5c5}' +
      '#xy-boot-fallback .xy-bf-ghost{background:#232b36;border-color:#3a4453;color:#dbe3ee}}'
    document.body.appendChild(style)
    document.body.appendChild(panel)
    document.getElementById('xy-bf-reload').onclick = function () { location.reload() }
    document.getElementById('xy-bf-reset').onclick = function () {
      var go = function () { location.replace(location.pathname + '?reset=' + Date.now()) }
      try {
        var jobs = []
        if (navigator.serviceWorker && navigator.serviceWorker.getRegistrations) {
          jobs.push(navigator.serviceWorker.getRegistrations().then(function (rs) {
            return Promise.all(rs.map(function (r) { return r.unregister() }))
          }))
        }
        if (window.caches && caches.keys) {
          jobs.push(caches.keys().then(function (ks) {
            return Promise.all(ks.map(function (k) { return caches.delete(k) }))
          }))
        }
        Promise.all(jobs).then(go, go)
      } catch (e) { go() }
    }
    return panel
  }

  // force=true：应用已经挂载但某个分包打不开时，也允许弹面板（一次性使用）
  function show(force) {
    if (shown) return
    if (!force && appReady()) return
    shown = true
    buildPanel().hidden = false
  }
  window.__xyBootFail = show

  // 应用挂载成功后自动撤掉，避免超时误报盖住界面
  var app = document.getElementById('app')
  if (app && window.MutationObserver) {
    var mo = new MutationObserver(function () {
      if (appReady()) {
        if (panel) panel.hidden = true
        shown = false
        mo.disconnect()
      }
    })
    mo.observe(app, { childList: true })
  }

  // 入口脚本 / 样式加载失败：提前判定，不用干等 9 秒
  window.addEventListener('error', function (e) {
    var t = e && e.target
    if (t && (t.tagName === 'SCRIPT' || t.tagName === 'LINK')) {
      setTimeout(function () { if (!appReady()) show() }, 500)
    }
  }, true)

  setTimeout(function () { show() }, 9000)
})()
