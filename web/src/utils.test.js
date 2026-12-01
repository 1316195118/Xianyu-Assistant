import test from 'node:test'
import assert from 'node:assert/strict'
import { fmtMoney, fmtMoneyPlain, fmtNum, shortTime } from './utils.js'

// 金额格式是报表、分享页、导出共用的口径，错一位就是十倍差错。
test('fmtMoney 千分位与两位小数', () => {
  assert.equal(fmtMoney(0), '¥0.00')
  assert.equal(fmtMoney(7.5), '¥7.50')
  assert.equal(fmtMoney(2167.5), '¥2,167.50')
  assert.equal(fmtMoney(1000000), '¥1,000,000.00')
  assert.equal(fmtMoney(-1234.5), '-¥1,234.50')
  assert.equal(fmtMoney(undefined), '¥0.00')
  assert.equal(fmtMoney(null), '¥0.00')
})

test('fmtMoney 四舍五入到分', () => {
  assert.equal(fmtMoney(0.005), '¥0.01')
  assert.equal(fmtMoney(1.004), '¥1.00')
  assert.equal(fmtMoney(-0.005), '-¥0.01')
})

test('fmtMoneyPlain 不带货币符号', () => {
  assert.equal(fmtMoneyPlain(2167.5), '2,167.50')
  assert.equal(fmtMoneyPlain(0), '0.00')
})

test('fmtNum 整数不需要小数', () => {
  assert.equal(fmtNum(1000), '1,000')
  assert.equal(fmtNum(0), '0')
  assert.equal(fmtNum('2500'), '2,500')
})

test('shortTime 截到分钟并替换 T', () => {
  assert.equal(shortTime('2026-12-01T10:20:30'), '2026-12-01 10:20')
  assert.equal(shortTime(''), '—')
  assert.equal(shortTime(null), '—')
})
