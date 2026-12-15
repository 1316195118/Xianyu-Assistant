import { clientId } from './clientId'
import { currentShopId } from './shopId'

// 附件文件名形如 25_d740d385b3c44593.png，中间那段随机 hex 就是内容指纹。
// 拿它当 ?v= 传回去，服务端才敢给「一年强缓存」；换图后文件名会变，缓存自然失效。
function attachVer(file) {
  const s = String(file || '')
  const m = /^\d+_([0-9a-f]+)\.[a-z]+$/i.exec(s)
  if (m) return m[1]
  return /^[0-9a-f]{8,}$/i.test(s) ? s : ''
}

// 首页会同时有多个面板读取同一份统计。相同店铺、相同地址的 GET 共用一个
// 请求，避免一打开页面就重复查库；请求完成后立即移除，不引入跨操作旧缓存。
const inflightGets = new Map()

// req 合并同店铺、同地址的并发 GET，写请求则直接发送。
async function req(url, opts = {}) {
  const method = String(opts.method || 'GET').toUpperCase()
  if (method !== 'GET') return doReq(url, opts)
  const key = String(currentShopId() || '') + '\n' + url
  const running = inflightGets.get(key)
  if (running) return running
  const p = doReq(url, opts).finally(() => {
    if (inflightGets.get(key) === p) inflightGets.delete(key)
  })
  inflightGets.set(key, p)
  return p
}

// fetchWithTimeout 给请求加超时中断，并把中断转成可读提示。
async function fetchWithTimeout(url, opts = {}, timeoutMs = 15000) {
  const ctrl = new AbortController()
  const timer = setTimeout(() => ctrl.abort(), timeoutMs)
  try {
    return await fetch(url, { ...opts, signal: ctrl.signal })
  } catch (e) {
    if (e && e.name === 'AbortError') throw new Error('请求超时，请检查网络或刷新重试')
    throw new Error('网络连接失败，请检查网络后重试')
  } finally {
    clearTimeout(timer)
  }
}

// doReq 添加客户端、店铺和超时信息，解析 JSON 并统一处理 401 与业务错误。
async function doReq(url, opts = {}) {
  // 每个请求带上客户端标识，实时同步事件据此区分「谁改的」
  const { timeoutMs = 15000, ...rest } = opts
  const headers = { 'X-Client-Id': clientId, ...(rest.headers || {}) }
  // 店铺上下文：服务端据此在每条查询上加 shop_id 条件。
  // 没选过店铺时不带，由服务端回落默认店铺（兼容老书签与脚本）。
  const sid = currentShopId()
  if (sid) headers['X-Shop-Id'] = String(sid)
  // 请求超时：服务重启、网络半断时 fetch 会一直挂着，页面就永远停在「正在加载…」。
  // 15 秒还没响应就当作失败往上抛，让页面能显示错误而不是无限转圈。
  let res
  try {
    res = await fetchWithTimeout(url, { ...rest, headers }, timeoutMs)
  } catch (e) {
    throw e
  }
  let data
  try {
    data = await res.json()
  } catch (e) {
    throw new Error('服务器返回异常')
  }
  if (!res.ok) {
    if (res.status === 401) {
      window.dispatchEvent(new Event('xy-unauthorized'))
    }
    const err = new Error(data?.error || `请求失败 (${res.status})`)
    err.status = res.status
    err.data = data      // 409 冲突时带 current，供编辑弹窗载入最新值
    throw err
  }
  return data
}

export const api = {
  // version 读取当前服务端版本。
  version() { return req('/api/version') },
  // shops 读取可访问店铺的基础信息。
  shops() { return req('/api/shops') },
  // authStatus 读取登录状态、角色和当前店铺会话。
  authStatus() { return req('/api/auth/status') },
  // shopLogin 使用店铺密码登录并建立该店铺会话。
  shopLogin(shopId, password) {
    return req('/api/auth/shop-login', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ shop_id: shopId, password })
    })
  },
  // createShop 新建店铺。
  createShop(payload) {
    return req('/api/shops', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload)
    })
  },
  // updateShop 修改店铺名称、颜色或密码等配置。
  updateShop(id, payload) {
    return req('/api/shops/' + id, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload)
    })
  },
  // deleteShop 删除指定店铺。
  deleteShop(id) {
    return req('/api/shops/' + id, { method: 'DELETE' })
  },
  // stats 读取首页和概览所需的经营统计。
  stats(params = {}) {
    const q = new URLSearchParams(params).toString()
    return req('/api/stats' + (q ? '?' + q : ''))
  },
  // list 按分页、筛选和排序参数读取明细列表。
  list(params = {}) {
    const q = new URLSearchParams(params).toString()
    return req('/api/records' + (q ? '?' + q : ''))
  },
  // 返回 { merged: true|false, item }
  // create 创建对应状态或数据。
  create(record) {
    return req('/api/records', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(record)
    })
  },
  // record 读取单条明细。
  record(id) { return req('/api/records/' + id) },
  // update 更新对应状态或数据。
  update(id, record) {
    return req('/api/records/' + id, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(record)
    })
  },
  // remove 移除指定项目并更新界面。
  remove(id) {
    return req('/api/records/' + id, { method: 'DELETE' })
  },
  // batchRemove 批量删除选中明细，并返回可撤销令牌。
  batchRemove(ids) {
    return req('/api/records/batch-delete', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ ids })
    })
  },
  // undo 使用撤销令牌恢复最近一次删除。
  undo(token) {
    return req('/api/undo', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ token })
    })
  },
  // trend 读取按月份或指定周期聚合的销售趋势。
  trend(params = {}) {
    const q = new URLSearchParams(params).toString()
    return req('/api/trend' + (q ? '?' + q : ''))
  },
  // purchases 读取可用于关联成本的未售买进单。
  purchases() { return req('/api/purchases') },
  // 批量给卖单补成本：把选中的卖单挂到同一个买进单
  // linkPurchases 将选中卖单关联到同一买进单。
  linkPurchases(data) {
    return req('/api/records/link-purchases', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(data) })
  },
  // 批量标记 / 取消「无成本」：代卖、寄卖、赠送这类本来就没有货品成本的卖单
  // markCostFree 批量设置或取消卖单的“无货品成本”标记。
  markCostFree(ids, free) {
    return req('/api/records/cost-free', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ ids, free }) })
  },
  // 智能挂成本：先取匹配建议（不写库），用户确认后再 apply
  // 闲鱼扫码登录
  // goofishQRStart 发起闲鱼扫码登录并取得二维码。
  goofishQRStart() { return req('/api/goofish/qr/start', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' }) },
  // goofishQRPoll 查询扫码登录结果。
  goofishQRPoll() { return req('/api/goofish/qr/poll', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' }) },
  // 待办角标：未挂成本卖单数
  // todoCount 读取未挂成本卖单等首页待办数量。
  todoCount() { return req('/api/records/todo-count') },
  // 月度利润目标（按店铺按月）
  // getMonthlyTarget 读取指定月份的利润目标。
  getMonthlyTarget(month) { return req('/api/monthly-target' + (month ? '?month=' + month : '')) },
  // saveMonthlyTarget 保存指定月份的利润目标。
  saveMonthlyTarget(month, target) {
    return req('/api/monthly-target', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ month, target }) })
  },
  // 同商品历史成交价：录入时给定价参考
  // priceHint 查询同商品历史成交价，供录入时定价参考。
  priceHint(product) { return req('/api/records/price-hint?product=' + encodeURIComponent(product || '')) },
  // autoLinkPreview 预览卖单与买进单的自动成本匹配建议。
  autoLinkPreview() { return req('/api/records/auto-link/preview') },
  // autoLinkApply 应用用户确认的自动成本关联。
  autoLinkApply(links) {
    return req('/api/records/auto-link/apply', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ links }) })
  },
  // 没有买进单的卖单：按售价比例估算后直接写单件成本
  // estimateCost 按售价比例为无采购单的卖单写入估算成本。
  estimateCost(items) {
    return req('/api/records/estimate-cost', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ items }) })
  },
  // ---------- 联单（N:M 多买多卖） ----------
  // productProfit 读取按商品归集的销量、成本、利润和在库数据。
  productProfit() { return req('/api/product-profit') },
  // groupsLite 读取带少量成员预览的联单列表。
  groupsLite() { return req('/api/groups?lite=1') },
  // 只取「id / 标题 / 完结状态 / 成员 id」，给明细和概览打标签用。
  // 完整版会把每个联单的商品明细和统计都算一遍，一个列表页没必要付这个代价。
  // groupsBrief 只读取联单编号、标题、状态和成员编号。
  groupsBrief() { return req('/api/groups?brief=1') },
  // group 读取单张联单的完整成员、外部成交和统计。
  group(id) { return req('/api/groups/' + id) },
  // createGroup 创建联单并关联记录或外部成交。
  createGroup(data) {
    return req('/api/groups', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(data) })
  },
  // updateGroup 修改联单标题、备注和成员。
  updateGroup(id, data) {
    return req('/api/groups/' + id, { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(data) })
  },
  // removeGroup 删除联单，但按业务规则保留其明细记录。
  removeGroup(id) { return req('/api/groups/' + id, { method: 'DELETE' }) },
  // 往已有联单里追加记录（幂等，不会覆盖别人刚加的成员）
  // addGroupItems 幂等追加记录到已有联单。
  addGroupItems(id, itemIds) {
    return req('/api/groups/' + id + '/items', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ item_ids: itemIds })
    })
  },
  // 只保存外部成交那一块（kind: sell | buy）
  // saveGroupExternals 整体保存联单中的外部买入或卖出。
  saveGroupExternals(id, kind, items, expectedUpdatedAt = '') {
    return req('/api/groups/' + id + '/externals', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ kind, items, expected_updated_at: expectedUpdatedAt })
    })
  },
  // settleGroup 标记或取消联单结算状态。
  settleGroup(id, settled) {
    return req('/api/groups/' + id + '/settle', {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ settled })
    })
  },
  // groupCandidates 查询可加入联单的候选记录。
  groupCandidates(params = {}) {
    const q = new URLSearchParams(params).toString()
    return req('/api/groups/candidates' + (q ? '?' + q : ''))
  },
  // 联单金额总览的分享链接：GET 读当前链接，POST 重新生成，DELETE 停止分享。
  // 分享挂在联单里：每张联单一条独立链接
  // groupShare 读取联单当前的公开分享链接。
  groupShare(gid) { return req('/api/share/groups?group_id=' + encodeURIComponent(gid)) },
  // createGroupShare 为指定联单生成或轮换公开分享令牌。
  createGroupShare(gid) { return req('/api/share/groups', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ group_id: gid }) }) },
  // stopGroupShare 撤销联单公开分享链接。
  stopGroupShare(gid) { return req('/api/share/groups?group_id=' + encodeURIComponent(gid), { method: 'DELETE' }) },
  // 合并建议：先给建议（相似标题的联单 / 同名散单），用户挑完再提交
  // groupMergeSuggestions 读取可合并联单和同名散单的匹配建议。
  groupMergeSuggestions() { return req('/api/groups/merge-suggestions') },
  // applyGroupMerge 应用选中的联单合并操作。
  applyGroupMerge(data) {
    return req('/api/groups/merge-apply', {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(data)
    })
  },
  // linkSale 将卖单与一个或多个买进单关联到联单。
  linkSale(data) {
    return req('/api/groups/link-sale', {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(data)
    })
  },
  async recognize(file) {
    const fd = new FormData()
    fd.append('image', file)
    // 与其它请求一致地声明客户端与店铺；multipart 不能手写 Content-Type
    const h = { 'X-Client-Id': clientId }
    const sid = currentShopId()
    if (sid) h['X-Shop-Id'] = String(sid)
    const res = await fetchWithTimeout('/api/recognize', { method: 'POST', headers: h, body: fd }, 120000)
    let data
    try {
      data = await res.json()
    } catch (e) {
      throw new Error('服务器返回异常')
    }
    if (!res.ok) {
      throw new Error(data?.error || `识别失败 (${res.status})`)
    }
    return data
  },
  // parseText 从粘贴文本中提取可录入的订单字段。
  parseText(text) {
    return req('/api/parse-text', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ text })
    })
  },
  // ---------- 客户端状态（草稿 / 界面偏好的服务端副本）----------
  // clientState 读取指定作用域的草稿或界面偏好副本。
  clientState(scope) { return req('/api/client-state?scope=' + encodeURIComponent(scope)) },
  // saveClientState 保存草稿或界面偏好的服务端副本。
  saveClientState(payload) {
    return req('/api/client-state', {
      method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload)
    })
  },
  // clearClientState 删除指定作用域或名称的客户端状态。
  clearClientState(scope, name) {
    const q = new URLSearchParams({ scope })
    if (name) q.set('name', name)
    return req('/api/client-state?' + q.toString(), { method: 'DELETE', timeoutMs: 8000 })
  },
  // ---------- 设置 ----------
  // getSettings 读取识别、备份、访问地址等全局设置。
  getSettings() { return req('/api/settings') },
  // saveSettings 保存全局应用设置。
  saveSettings(s) {
    return req('/api/settings', {
      method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(s)
    })
  },
  // verifySettings 使用当前视觉模型配置发起最小连通性验证。
  verifySettings() {
    return req('/api/settings/verify', { method: 'POST' })
  },
  // ---------- 鉴权 ----------
  // authStatus 读取登录状态、角色和店铺密码要求。
  authStatus() { return req('/api/auth/status') },
  // login 使用全局管理员或只读密码登录。
  login(password) {
    return req('/api/auth/login', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ password })
    })
  },
  // logout 清除当前登录会话。
  logout() { return req('/api/auth/logout', { method: 'POST' }) },
  // setPassword 设置、修改或关闭全局访问密码。
  setPassword(data) {
    return req('/api/auth/password', {
      method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(data)
    })
  },
  // ---------- 在线更新 ----------
  // updateCheck 查询 GitHub 最新正式 Release。
  updateCheck() { return req('/api/update/check', { timeoutMs: 30000 }) },
  // updateApply 下载、校验并安装当前平台更新。
  updateApply() {
    return req('/api/update/apply', {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}', timeoutMs: 120000
    })
  },
  // updateProgress 读取自更新任务进度。
  updateProgress() { return req('/api/update/progress', { timeoutMs: 8000 }) },
  // saveUpdateConfig 保存访问 GitHub 时使用的代理配置。
  saveUpdateConfig(payload) {
    return req('/api/update/config', {
      method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload)
    })
  },
  // ---------- 备份 ----------
  // getBackups 读取备份配置与已有备份文件。
  getBackups() { return req('/api/backups') },
  // saveBackupConfig 保存自动备份开关、间隔和保留数量。
  saveBackupConfig(cfg) {
    return req('/api/backups', {
      method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(cfg)
    })
  },
  // runBackup 立即生成数据库和附件完整备份。
  runBackup() { return req('/api/backups', { method: 'POST' }) },
  // previewBackup 在恢复前读取备份与当前账本的记录、联单和附件差异。
  previewBackup(name) {
    return req('/api/backups/preview', {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name })
    })
  },
  // restoreBackup 从指定备份恢复数据库和附件。
  restoreBackup(name) {
    return req('/api/backups/restore', {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name })
    })
  },
  // deleteBackup 删除指定备份并返回撤销令牌。
  deleteBackup(name) { return req('/api/backups/' + encodeURIComponent(name), { method: 'DELETE' }) },
  // backupUrl 生成备份文件下载地址。
  backupUrl(name) { return '/api/backups/' + encodeURIComponent(name) },
  // drillBackup 对指定备份（不传则最新一份）做一次恢复演练。
  drillBackup(name) {
    return req('/api/backups/drill', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(name ? { name } : {})
    })
  },
  // drillSummary 读取上次恢复演练的时间与结果。
  drillSummary() { return req('/api/backups/drill') },
  // ---------- 导出 / 导入 ----------
  // 导出走浏览器直链（location.href / <a download>），无法携带 X-Shop-Id，
  // 所以必须把店铺拼进 query。否则在店铺 B 点导出，拿到的是默认店铺的数据。
  exportUrl(format, columns) {
    const p = new URLSearchParams()
    if (format === 'csv' || format === 'profit' || format === 'xlsx') p.set('format', format)
    if (columns && columns.length) p.set('columns', columns.join(','))
    const sid = currentShopId()
    if (sid) p.set('shop', String(sid))
    const q = p.toString()
    return '/api/export' + (q ? '?' + q : '')
  },
  // 批量导入前查重：把订单号丢给服务端，返回已存在的 {订单号: 记录id}
  // existsOrders 批量查询订单号是否已经导入。
  existsOrders(orderNos) {
    return req('/api/records/exists', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ order_nos: orderNos })
    })
  },
  // importData 按指定模式导入备份数据。
  importData(mode, data) {
    return req('/api/import', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ mode, data })
    })
  },
  // ---------- 支付宝账单导入（手续费按订单号、快递费按发货时间） ----------
  // alipayPreview 解析支付宝账单并预览手续费与运费匹配结果。
  alipayPreview(file) {
    const fd = new FormData()
    fd.append('file', file)
    return req('/api/alipay/preview', { method: 'POST', body: fd })
  },
  // alipayApply 将确认后的支付宝账单数据写入记录。
  alipayApply(payload) {
    return req('/api/alipay/apply', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload)
    })
  },
  // alipayUndo 撤销最近一次支付宝账单应用。
  alipayUndo() { return req('/api/alipay/undo', { method: 'POST' }) },
  // 弃单（on=true 生效，false 取消）
  // discardRecord 标记或取消弃单状态，记录金额仍保留。
  discardRecord(id, on) {
    return req('/api/records/' + id + '/discard', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ on: !!on })
    })
  },
  // ---------- 闲鱼同步 ----------
  // goofishStatus 读取当前店铺的闲鱼绑定与同步状态。
  goofishStatus() { return req('/api/goofish/status') },
  // goofishBridgeToken 生成浏览器扩展配对令牌。
  goofishBridgeToken() {
    return req('/api/goofish/bridge/token', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' })
  },
  // revokeGoofishBridgeToken 撤销当前店铺的浏览器扩展配对令牌。
  revokeGoofishBridgeToken() {
    return req('/api/goofish/bridge/token', { method: 'DELETE' })
  },
  // goofishLogin 验证并保存当前店铺的闲鱼 Cookie。
  goofishLogin(cookie) {
    return req('/api/goofish/login', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ cookie })
    })
  },
  // goofishLogout 清除当前店铺的闲鱼登录态。
  goofishLogout() { return req('/api/goofish/logout', { method: 'POST' }) },
  // goofishPing 检测当前店铺闲鱼订单接口的可用性。
  goofishPing() { return req('/api/goofish/ping', { method: 'POST' }) },
  // goofishAuto 配置自动同步天数、时间窗口和历史账单回溯。
  goofishAuto(days, window, backfill) {
    const body = { days, window: window || 0 }
    if (typeof backfill === 'boolean') body.backfill = backfill
    return req('/api/goofish/auto', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body)
    })
  },
  // goofishKeepAlive 开关闲鱼后台会话保活。
  goofishKeepAlive(on) {
    return req('/api/goofish/keepalive', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ on: !!on })
    })
  },
  // goofishPreview 拉取并核对闲鱼订单，生成不写库的同步预览。
  goofishPreview(months, backfillMonths, backfillOffset = 0, backfillFrom = '', backfillTo = '') {
    return req('/api/goofish/preview', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      timeoutMs: 30 * 60 * 1000,
      body: JSON.stringify({
        months,
        backfill_months: backfillMonths === 0 ? 0 : (backfillMonths || 0),
        backfill_offset: Math.max(0, Number(backfillOffset) || 0),
        backfill_from: backfillFrom || '',
        backfill_to: backfillTo || ''
      })
    })
  },
  // goofishSyncNow 按最近同步窗口立即执行一次后台同步。
  goofishSyncNow() {
    return req('/api/goofish/sync-now', { method: 'POST' })
  },
  // goofishApply 将预览中选中的闲鱼订单写入当前店铺。
  goofishApply(payload) {
    return req('/api/goofish/apply', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload)
    })
  },
  // ---------- 开源许可 ----------
  // getLicenses 读取构建产物中的第三方许可证索引。
  getLicenses() { return req('/licenses/index.json') },
  // ---------- 1:N 匹配 ----------
  // match 查询名称相近且可关联的记录。
  match(payload) {
    return req('/api/match', {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload)
    })
  },
  // ---------- 运费标签 ----------
  // getTags 读取运费标签列表。
  getTags() { return req('/api/tags') },
  // addTag 新建运费标签。
  addTag(name) {
    return req('/api/tags', {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name })
    })
  },
  // ---------- 增强能力 ----------
  // undoOps 读取近期可撤销的操作快照。
  undoOps() { return req('/api/undo/ops') },
  // discardUndo 删除指定撤销快照，使其不再占用空间。
  discardUndo(token) {
    return req('/api/undo/ops?token=' + encodeURIComponent(token), { method: 'DELETE' })
  },
  // batchUpdate 批量修改选中记录的指定字段。
  batchUpdate(ids, fields) {
    return req('/api/records/batch-update', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ ids, fields })
    })
  },
  // statsExtras 读取首页扩展统计指标。
  statsExtras() { return req('/api/stats/extras') },
  // consignStats 读取寄卖和代采的待结算统计。
  consignStats(params = {}) {
    const q = new URLSearchParams(params).toString()
    return req('/api/consign/stats' + (q ? '?' + q : ''))
  },
  // consignOwners 读取寄卖与代采归属人列表。
  consignOwners() { return req('/api/consign/owners') },
  // consignAssignOwner 批量设置寄卖或代采记录的归属人。
  consignAssignOwner(payload) {
    return req('/api/consign/assign-owner', {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload)
    })
  },
  // consignSettle 创建寄卖或代采结算单。
  consignSettle(payload) {
    return req('/api/consign/settle', {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload)
    })
  },
  // consignSettlements 查询寄卖与代采结算历史。
  consignSettlements(params = {}) {
    const q = new URLSearchParams(params).toString()
    return req('/api/consign/settlements' + (q ? '?' + q : ''))
  },
  // deleteConsignSettlement 撤销指定寄卖结算单。
  deleteConsignSettlement(id) {
    return req('/api/consign/settlements/' + id, { method: 'DELETE' })
  },
  // 月结快照：读某月快照 + 变动解释。
  monthlySnapshot(month) {
    return req('/api/operations/monthly-snapshot?month=' + encodeURIComponent(month))
  },
  // settleMonth 给某月拍快照（已有则覆盖）。
  settleMonth(month, note = '') {
    return req('/api/operations/monthly-snapshot', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ month, note })
    })
  },
  // monthlySnapshots 列出已结账月份。
  monthlySnapshots() { return req('/api/operations/monthly-snapshots') },
  // dropMonth 作废某月快照（不动明细）。
  dropMonth(month) {
    return req('/api/operations/monthly-snapshot/' + encodeURIComponent(month), { method: 'DELETE' })
  },
  // 售后退款 / 退货：只记录，不冲减利润与库存。
  // afterSales 列出售后记录（可按 status / item_id 过滤）。
  afterSales(params = {}) {
    const q = new URLSearchParams(params).toString()
    return req('/api/after-sales' + (q ? '?' + q : ''))
  },
  // createAfterSale 登记一条售后。
  createAfterSale(data) {
    return req('/api/after-sales', {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(data)
    })
  },
  // updateAfterSale 修改售后记录。
  updateAfterSale(id, data) {
    return req('/api/after-sales/' + id, {
      method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(data)
    })
  },
  // deleteAfterSale 删除售后记录。
  deleteAfterSale(id) {
    return req('/api/after-sales/' + id, { method: 'DELETE' })
  },
  // ocrFeedback 提交识别校正样本，用于改进后续解析。
  ocrFeedback(data) {
    return req('/api/ocr-feedback', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(data)
    })
  },
  // verifyBackup 校验最新完整备份的数据库和附件内容。
  verifyBackup() { return req('/api/backup/verify') },
  // ---------- 站外通知（Webhook） ----------
  // getWebhook 读取通知配置；地址只回显主机名，不含 token。
  getWebhook() { return req('/api/webhook') },
  // saveWebhook 保存通知地址与开关。
  saveWebhook(cfg) {
    return req('/api/webhook', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(cfg)
    })
  },
  // testWebhook 发一条测试通知，确认地址可用。
  testWebhook() {
    return req('/api/webhook/test', {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}'
    })
  },
  // ---------- 经营中心 ----------
  // operationsHealth 读取经营中心数据体检结果。
  operationsHealth() { return req('/api/operations/health') },
  // operationsTodos 读取经营异常和待处理事项。
  operationsTodos() { return req('/api/operations/todos') },
  // operationsAudit 分页查询操作审计记录。
  operationsAudit(params = {}) {
    const q = new URLSearchParams(params).toString()
    return req('/api/operations/audit' + (q ? '?' + q : ''))
  },
  // operationsAuditExportUrl 生成带当前店铺和筛选条件的审计 CSV 下载地址。
  operationsAuditExportUrl(params = {}) {
    const p = new URLSearchParams(params)
    const sid = currentShopId()
    if (sid) p.set('shop', String(sid))
    const q = p.toString()
    return '/api/operations/audit/export' + (q ? '?' + q : '')
  },
  // operationsQualityTrend 读取经营数据质量评分趋势。
  operationsQualityTrend(days = 84) {
    return req('/api/operations/quality-trend?days=' + encodeURIComponent(days))
  },
  // operationsTransport 读取物流费用与订单匹配结果。
  operationsTransport() { return req('/api/operations/transport') },
  // operationsTransportImport 预检或导入物流费用行。
  operationsTransportImport(rows, apply = false, force = false, source = 'CSV') {
    return req('/api/operations/transport/import', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ rows, apply: !!apply, force: !!force, source })
    })
  },
  // operationsFees 读取平台服务费差异与核销状态。
  operationsFees() { return req('/api/operations/fees') },
  // operationsFeeReconcile 确认并保存服务费差额核销结果。
  operationsFeeReconcile(payload) {
    return req('/api/operations/fees/reconcile', {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload)
    })
  },
  // operationsOwnerStatement 生成指定归属人的结算对账单。
  operationsOwnerStatement(owner, kind = 'sell', params = {}) {
    const q = new URLSearchParams({ ...params, kind }).toString()
    return req('/api/operations/owners/' + encodeURIComponent(owner) + '/statement' + (q ? '?' + q : ''))
  },
  // operationsLots 读取商品批次、库龄和剩余库存。
  operationsLots() { return req('/api/operations/lots') },
  // operationsCashflow 读取最近月份采购支出、销售回款和在库资金。
  operationsCashflow(months = 12) {
    return req('/api/operations/cashflow?months=' + encodeURIComponent(months))
  },
  // operationsSupplierProfit 读取供应商与采购批次的成本和利润归因。
  operationsSupplierProfit(months = 12) {
    return req('/api/operations/supplier-profit?months=' + encodeURIComponent(months))
  },
  // saveLotMeta 保存批次备注、来源等元数据。
  saveLotMeta(payload) {
    return req('/api/operations/lots/meta', {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload)
    })
  },
  // operationsPricing 读取基于库存成本与目标毛利的定价建议。
  operationsPricing(params = {}) {
    const q = new URLSearchParams(params).toString()
    return req('/api/operations/pricing' + (q ? '?' + q : ''))
  },
  // operationsMultiShop 读取多店铺经营对比指标。
  operationsMultiShop() { return req('/api/operations/multi-shop') },
  // attachmentUrl 生成带缩略图宽度和内容版本参数的附件地址。
  attachmentUrl(id, opts = {}) {
    // w=缩略图宽度（手机上列表只要几十像素，没必要拉 1MB 原图）
    // file=记录里的附件文件名，用来取版本号，命中服务端一年强缓存
    const p = new URLSearchParams()
    if (opts.w) p.set('w', String(opts.w))
    const v = attachVer(opts.file)
    if (v) p.set('v', v)
    const q = p.toString()
    return '/api/records/' + id + '/attachment' + (q ? '?' + q : '')
  },
  // uploadAttachment 上传记录图片，并携带客户端与店铺上下文。
  uploadAttachment(id, file) {
    const fd = new FormData()
    fd.append('image', file)
    // 必须带 X-Client-Id：服务端据此标注事件发起者，缺了它，
    // 自己上传的附件会被实时通道当成「别人改了」并弹提示。
    // 同理要带 X-Shop-Id，否则全局会话下会落到默认店铺。
    // 注意不能设 Content-Type，交给浏览器生成 multipart boundary。
    const headers = { 'X-Client-Id': clientId }
    const sid = currentShopId()
    if (sid) headers['X-Shop-Id'] = String(sid)
    return fetchWithTimeout('/api/records/' + id + '/attachment', { method: 'POST', headers, body: fd }, 120000)
      .then(async (r) => {
        const d = await r.json().catch(() => ({}))
        if (!r.ok) throw new Error(d.error || '上传失败')
        return d
      })
  }
}

/**
 * 下载导出文件。
 *
 * 以前是 `location.href = '/api/export?...'` 一步直连，浏览器接管后就再没有
 * 任何信号了：手机上下载慢，页面毫无变化，很容易以为没点上、连点三次。
 * 这里改成 fetch 拿 Blob，页面能明确知道「开始 / 完成 / 失败」三个状态。
 * 明细几十 KB，一次性读进内存没有压力。
 */
export async function downloadFile(url, fallbackName = 'download') {
  const res = await fetchWithTimeout(url, { credentials: 'same-origin' }, 120000)
  if (!res.ok) {
    let msg = `导出失败（${res.status}）`
    try {
      const j = await res.json()
      if (j?.error) msg = j.error
    } catch (e) { /* 非 JSON 错误体，用默认文案 */ }
    throw new Error(msg)
  }
  const blob = await res.blob()
  // 服务端在 Content-Disposition 里给了带店铺与时间的文件名，优先沿用
  let name = fallbackName
  const cd = res.headers.get('Content-Disposition') || ''
  const star = /filename\*=UTF-8''([^;]+)/i.exec(cd)
  const plain = /filename="?([^";]+)"?/i.exec(cd)
  if (star) { try { name = decodeURIComponent(star[1]) } catch (e) { name = fallbackName } }
  else if (plain) name = plain[1]
  const href = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = href
  a.download = name
  document.body.appendChild(a)
  a.click()
  a.remove()
  // setTimeout 延迟释放下载对象 URL，避免浏览器长时间占用内存。
  setTimeout(() => URL.revokeObjectURL(href), 4000)
  return { name, size: blob.size }
}
