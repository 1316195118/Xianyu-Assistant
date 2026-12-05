// fmtMoney 格式化成带 ¥ 与千分位的两位小数。
export function fmtMoney(n) {
  const v = Number(n || 0)
  const sign = v < 0 ? '-' : ''
  return sign + '¥' + Math.abs(v).toLocaleString('zh-CN', { minimumFractionDigits: 2, maximumFractionDigits: 2 })
}

// fmtMoneyPlain 只做千分位与两位小数，不带货币符号。
export function fmtMoneyPlain(n) {
  const v = Number(n || 0)
  return v.toLocaleString('zh-CN', { minimumFractionDigits: 2, maximumFractionDigits: 2 })
}

// fmtNum 按中文习惯给数字加千分位。
export function fmtNum(n) {
  return Number(n || 0).toLocaleString('zh-CN')
}

/**
 * 复制文本。内网 http 部署（如 10.10.10.251:18083）不是安全上下文，
 * navigator.clipboard 直接不可用，所以必须带 execCommand 兜底，
 * 否则「复制分享链接」在用户自己的部署里会静默失败。
 */
export async function copyText(text) {
  const s = String(text || '')
  if (!s) return false
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(s)
      return true
    }
  } catch (e) { /* 落到下面的兜底 */ }
  try {
    const ta = document.createElement('textarea')
    ta.value = s
    ta.setAttribute('readonly', '')
    ta.style.position = 'fixed'
    ta.style.top = '-1000px'
    ta.style.opacity = '0'
    document.body.appendChild(ta)
    ta.select()
    ta.setSelectionRange(0, s.length)
    const ok = document.execCommand('copy')
    document.body.removeChild(ta)
    return ok
  } catch (e) {
    return false
  }
}

// shortTime 把时间字符串截到「YYYY-MM-DD HH:mm」。
export function shortTime(s) {
  if (!s) return '—'
  return String(s).replace('T', ' ').slice(0, 16)
}

// todayStr 返回本地时区的 YYYY-MM-DD。
export function todayStr() {
  const d = new Date()
  const p = (x) => String(x).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}`
}
