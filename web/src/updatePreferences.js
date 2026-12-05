const DAILY_ENABLED_KEY = 'xy-daily-update-check'
const LAST_CHECK_KEY = 'xy-daily-update-last-check'
const NOTIFIED_RELEASE_KEY = 'xy-update-notified-release'

let memoryEnabled = false
let memoryLastCheck = ''
let memoryNotifiedRelease = ''

// read 读取并返回已持久化的配置值。
function read(key, fallback = '') {
  try {
    return localStorage.getItem(key) || fallback
  } catch (e) {
    return fallback
  }
}

// write 将配置值写入持久化存储。
function write(key, value) {
  try {
    localStorage.setItem(key, value)
  } catch (e) {
    /* 隐私模式下仍用内存状态，至少保证本次会话不重复 */
  }
}

function localDay(date = new Date()) {
  return `${date.getFullYear()}-${String(date.getMonth() + 1).padStart(2, '0')}-${String(date.getDate()).padStart(2, '0')}`
}

// dailyUpdateCheckEnabled 读取每日检查开关，存储不可用时用内存值。
export function dailyUpdateCheckEnabled() {
  return read(DAILY_ENABLED_KEY) === '1' || memoryEnabled
}

// setDailyUpdateCheckEnabled 保存每日检查开关。
export function setDailyUpdateCheckEnabled(enabled) {
  memoryEnabled = !!enabled
  write(DAILY_ENABLED_KEY, enabled ? '1' : '0')
}

function lastDailyUpdateCheck() {
  return read(LAST_CHECK_KEY, memoryLastCheck)
}

// dailyUpdateCheckedToday 判断今天是否已经检查过版本。
export function dailyUpdateCheckedToday() {
  const value = lastDailyUpdateCheck()
  if (!value) return false
  const date = new Date(value)
  return Number.isFinite(date.getTime()) && localDay(date) === localDay()
}

// markDailyUpdateChecked 记录本次检查时间。
export function markDailyUpdateChecked() {
  memoryLastCheck = new Date().toISOString()
  write(LAST_CHECK_KEY, memoryLastCheck)
}

// 先占位再发请求，多个标签页同时打开时也只会有一个真正执行每日检查。
export function claimDailyUpdateCheck() {
  if (!dailyUpdateCheckEnabled() || dailyUpdateCheckedToday()) return false
  const stamp = new Date().toISOString()
  memoryLastCheck = stamp
  write(LAST_CHECK_KEY, stamp)
  return lastDailyUpdateCheck() === stamp
}

// dailyUpdateCheckHint 生成「上次检查 …」的说明文字。
export function dailyUpdateCheckHint() {
  const value = lastDailyUpdateCheck()
  if (!value) return '尚未检查'
  const date = new Date(value)
  if (!Number.isFinite(date.getTime())) return '尚未检查'
  return `上次检查 ${date.toLocaleString('zh-CN', {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit'
  })}`
}

// releaseToken 组合仓库和版本号，用作本次 Release 通知的唯一标识。
function releaseToken(result) {
  const version = String(result?.latest || '').trim()
  if (!version) return ''
  return `${String(result?.repo || 'default').trim()}@${version}`
}

// updateReleaseNotified 判断当前 Release 是否已经提醒过用户。
export function updateReleaseNotified(result) {
  const token = releaseToken(result)
  return !!token && (read(NOTIFIED_RELEASE_KEY, memoryNotifiedRelease) === token)
}

// markUpdateReleaseNotified 记录当前 Release 已提醒，避免重复通知。
export function markUpdateReleaseNotified(result) {
  const token = releaseToken(result)
  if (!token) return
  memoryNotifiedRelease = token
  write(NOTIFIED_RELEASE_KEY, token)
}
