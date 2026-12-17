import { expect, type Locator, type Page, type TestInfo } from '@playwright/test'
import fs from 'node:fs'
import path from 'node:path'

export const EMAIL = process.env.E2E_EMAIL ?? 'admin@dapeng.local'
export const PASSWORD = process.env.E2E_PASSWORD ?? ''
export const REAL = process.env.E2E_REAL_MODEL === '1'
const SHOTS = process.env.E2E_SHOTS_DIR ?? path.join(__dirname, '..', 'screenshots')

// 页面上出现的 JS 异常和控制台错误都算失败：客户用的时候也会碰到。
export function watchErrors(page: Page): string[] {
  const errors: string[] = []
  const add = (s: string) => {
    errors.push(s)
    console.log(`[浏览器] ${s}`) // 立即打印，测试中途失败时也能在日志里看到
  }
  page.on('pageerror', (e) => add(`页面异常：${e.message}\n${e.stack ?? ''}`))
  page.on('console', (m) => {
    if (m.type() === 'error' && !/Failed to load resource: the server responded with a status of 4\d\d/.test(m.text())) add(`控制台错误：${m.text()}`)
  })
  return errors
}

export async function login(page: Page) {
  if (!PASSWORD) throw new Error('需要设置 E2E_PASSWORD')
  await page.goto('/')
  await page.getByLabel('邮箱').fill(EMAIL)
  await page.getByLabel('密码').fill(PASSWORD)
  await page.getByRole('button', { name: '登录' }).click()
  await expect(page.locator('.sidebar .brand-name')).toHaveText('Dapeng Agent')
}

export async function open(page: Page, hash: string, heading: string | RegExp) {
  await page.goto(`/#/${hash}`)
  await expect(page.locator('main h2').first()).toHaveText(heading)
}

export async function tab(page: Page, name: string) {
  // 选项卡可能是普通按钮，也可能带 role="tab"；按按钮上的文字精确匹配
  const re = new RegExp(`^\\s*${name.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}\\s*$`)
  await page.locator('.tabs, .seg').locator('button').filter({ hasText: re }).first().click()
}

// 截整页图，文件名带项目名（desktop / mobile），方便验收报告引用。
export async function shot(page: Page, info: TestInfo, name: string, mask: Locator[] = []) {
  const dir = path.join(SHOTS, info.project.name)
  fs.mkdirSync(dir, { recursive: true })
  await page.waitForLoadState('networkidle').catch(() => {})
  await page.screenshot({ path: path.join(dir, `${name}.jpg`), fullPage: true, type: 'jpeg', quality: 70, mask })
}
