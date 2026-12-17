import { expect, test } from '@playwright/test'
import { login, open, shot, watchErrors } from './helpers'

// 手机宽度下每个页面都要能看、能点，不能出现横向滚动把内容挤出屏幕。
const PAGES: [string, string][] = [
  ['chat', '智能体对话'],
  ['kb', '知识库（RAG）'],
  ['prompts', '提示词工程'],
  ['workflows', '工作流编排'],
  ['eval', '评测与调优'],
  ['frameworks', 'LangChain · LlamaIndex'],
  ['observe', '运行监控'],
  ['members', '成员'],
  ['audit', '审计日志'],
  ['admin', '平台管理'],
  ['account', '账号设置'],
]

test('手机布局', async ({ page }, info) => {
  const errors = watchErrors(page)
  await page.goto('/')
  await shot(page, info, '00-login')
  await login(page)
  for (const [hash, heading] of PAGES) {
    await open(page, hash, heading)
    await shot(page, info, hash)
    // 手机浏览器会把过宽的页面整体缩小来适配，innerWidth 也会跟着变大，所以要跟设备宽度比
    const width = page.viewportSize()!.width
    const overflow = await page.evaluate((w) => Math.max(document.documentElement.scrollWidth, document.body.scrollWidth) - w, width)
    expect.soft(overflow, `${heading} 页面在手机上横向溢出 ${overflow}px`).toBeLessThanOrEqual(1)
  }
  expect(errors, errors.join('\n')).toEqual([])
})
