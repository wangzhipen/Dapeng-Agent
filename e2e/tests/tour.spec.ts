import path from 'node:path'
import { expect, test, type Locator } from '@playwright/test'
import { login, open, REAL, shot, tab, watchErrors } from './helpers'

// 等一条助手消息结束：要么显示用时（成功），要么显示错误；出错时把错误内容带进失败信息。
async function finished(answer: Locator) {
  await expect(answer.locator('.meta, .bubble.error').first()).toBeVisible()
  const err = answer.locator('.bubble.error')
  if (await err.count()) throw new Error(`对话出错：${await err.first().innerText()}`)
}

// 按客户的使用顺序走一遍所有功能：每一步都真的点按钮、等结果，并截图。
// 演示模式（CI）和真实模型（验收）共用这一份；依赖模型措辞的检查用 expect.soft，
// 只记录不打断，界面和接口本身出错才算硬失败。

test('完整功能巡检', async ({ page }, info) => {
  const errors = watchErrors(page)

  await test.step('登录', async () => {
    await page.goto('/')
    await shot(page, info, '00-login')
    await login(page)
  })

  await test.step('智能体对话：知识库问答带引用', async () => {
    await open(page, 'chat', '智能体对话')
    await shot(page, info, '01-chat-empty')
    await page.locator('.composer textarea').fill('出差住宿每晚最多报销多少钱？')
    await page.getByRole('button', { name: '发送' }).click()
    const answer = page.locator('.msg.assistant').last()
    await finished(answer)
    await expect.soft(answer.locator('.bubble').first()).toContainText('500')
    await expect.soft(answer.locator('.citations details').first()).toBeVisible()
    await shot(page, info, '02-chat-rag')
    // 重新回答：仍然只有一问一答，回答重新生成
    await answer.getByRole('button', { name: '重新回答' }).click()
    await finished(page.locator('.msg.assistant').last())
    await expect(page.locator('.msg.user')).toHaveCount(1)
    await expect(page.locator('.msg.assistant')).toHaveCount(1)
  })

  await test.step('智能体对话：写操作需要人工确认', async () => {
    await page.getByRole('button', { name: '新对话' }).click()
    await page.locator('.composer textarea').fill('帮我创建工单：3 楼会议室的投影仪坏了，优先级中')
    await page.getByRole('button', { name: '发送' }).click()
    const answer = page.locator('.msg.assistant').last()
    const confirm = answer.getByRole('button', { name: '确认执行' })
    const done = answer.locator('.meta, .bubble.error')
    await expect(confirm.or(done).first()).toBeVisible()
    if (await confirm.isVisible()) {
      await shot(page, info, '03-chat-confirm')
      await confirm.click()
      await finished(page.locator('.msg.assistant').last())
      await expect.soft(page.locator('.tool-step').filter({ hasText: 'ticket_create' }).first()).toContainText('完成')
    } else {
      expect.soft(false, '模型没有调用创建工单的工具').toBe(true)
    }
    await shot(page, info, '04-chat-tool-done')
  })

  await test.step('对话记录：保存、搜索、刷新后还在、导出', async () => {
    const items = page.locator('.conv-body li')
    await expect.poll(() => items.count(), { message: '两个对话都应该出现在历史列表里' }).toBeGreaterThanOrEqual(2)
    await page.getByPlaceholder('搜索标题或内容').fill('投影仪')
    await expect(items).toHaveCount(1)
    await items.first().locator('.conv-item').click()
    await expect(page.locator('.msg.user').first()).toContainText('投影仪')
    await page.getByPlaceholder('搜索标题或内容').fill('')
    await page.reload()
    await expect(page.locator('main h2').first()).toBeVisible()
    await expect.poll(() => items.count(), { message: '刷新后对话记录应该还在' }).toBeGreaterThanOrEqual(2)
    await shot(page, info, '05-chat-history')
    await items.first().locator('summary').click()
    const download = page.waitForEvent('download')
    await items.first().getByRole('button', { name: '导出 Markdown' }).click()
    expect((await download).suggestedFilename()).toMatch(/\.md$/)
  })

  await test.step('知识库：导入、检索调试、切分预览、检索配置', async () => {
    await open(page, 'kb', '知识库（RAG）')
    const title = `验收用文档 ${Date.now()}`
    await page.getByPlaceholder('标题，例如：会议室预订规则').fill(title)
    await page.locator('textarea').first().fill('# 访客管理\n## 登记\n访客需要提前一天在前台系统登记，当天凭身份证领取临时门禁卡。\n## 停车\n访客车辆可以停在 B2 层访客车位，最多 4 小时免费。')
    await page.getByRole('button', { name: '导入', exact: true }).click()
    await expect(page.getByRole('cell', { name: title, exact: true })).toBeVisible()
    await shot(page, info, '10-kb-docs')

    // 上传 Word 和 PDF（仓库里的样例文件），两个都要解析成功
    const testdata = path.resolve(__dirname, '../../internal/docparse/testdata')
    await page.locator('input[type=file]').setInputFiles([path.join(testdata, 'policy.docx'), path.join(testdata, 'policy.pdf')])
    await expect(page.locator('.upload-list li.ok')).toHaveCount(2, { timeout: REAL ? 5 * 60_000 : 60_000 })
    await shot(page, info, '10b-kb-upload')

    await tab(page, '检索调试')
    await page.getByPlaceholder('输入一个员工可能会问的问题').fill('访客车辆停哪里，免费多久？')
    await page.getByRole('button', { name: '检索', exact: true }).click()
    await expect(page.getByText(/最终结果（\d+ 条）/)).toBeVisible()
    await expect.soft(page.locator('main')).toContainText('B2')
    await shot(page, info, '11-kb-debug')

    await tab(page, '切分预览')
    await page.getByRole('button', { name: '预览切分' }).click()
    await expect(page.getByRole('button', { name: '预览切分' })).toBeEnabled()
    await shot(page, info, '12-kb-chunk')

    await tab(page, '检索配置')
    await expect(page.getByRole('heading', { name: '检索配置' })).toBeVisible()
    await shot(page, info, '13-kb-config')
  })

  await test.step('提示词：新建版本', async () => {
    await open(page, 'prompts', '提示词工程')
    await page.getByRole('button', { name: '基于当前版本新建' }).click()
    const ver = `e2e${Date.now() % 100000}`
    await page.getByPlaceholder('版本号').fill(ver)
    await page.getByPlaceholder('这一版改了什么').fill('浏览器验收新建的版本')
    await page.getByRole('button', { name: '保存新版本' }).click()
    await expect(page.getByRole('button', { name: new RegExp(ver) })).toBeVisible()
    await shot(page, info, '20-prompts')
  })

  await test.step('工作流：运行并审批', async () => {
    await open(page, 'workflows', '工作流编排')
    await page.locator('.list-item').first().click()
    await expect(page.locator('.wf-canvas .wf-node').nth(1)).toBeVisible()
    await shot(page, info, '29-workflow-canvas')
    await page.getByRole('button', { name: '运行', exact: true }).click()
    await page.getByRole('button', { name: '开始运行' }).click()
    const output = page.getByRole('heading', { name: '最终输出' })
    const approve = page.getByRole('button', { name: '同意并继续' })
    for (let i = 0; i < 3; i++) {
      await expect(output.or(approve).or(page.locator('main .error'))).toBeVisible()
      if (!(await approve.isVisible())) break
      await shot(page, info, '30-workflow-approval')
      await approve.click()
      await expect(approve).toBeHidden()
    }
    await expect(output).toBeVisible()
    await shot(page, info, '31-workflow-done')
  })

  await test.step('工作流：可视化新建、试运行、保存、触发设置', async () => {
    await open(page, 'workflows', '工作流编排')
    const id = `e2e-flow-${Date.now() % 100000}`
    await page.getByRole('button', { name: '新建流程' }).click()
    await page.getByLabel('流程名称').fill('浏览器验收流程')
    await page.getByLabel('流程 ID').fill(id)
    await page.getByRole('button', { name: '创建', exact: true }).click()
    await expect(page.locator('.wf-title')).toContainText(id)
    // 空白流程自带一个结束节点；选中它时添加的节点会插到它前面
    await expect(page.locator('.wf-canvas .wf-node')).toHaveCount(2)
    await page.locator('.wf-canvas .wf-node', { hasText: '结束' }).click()
    await page.locator('.wf-palette').getByRole('button', { name: '代码' }).click()
    await page.locator('.wf-inspector').getByRole('textbox', { name: '代码' }).fill('return [1, 2, 3].map((x) => x * 2)')
    await page.locator('.wf-canvas .wf-node', { hasText: '结束' }).click()
    await page.locator('.wf-inspector').getByLabel('流程结果').fill('{{steps.code1}}')
    await expect(page.locator('.wf-canvas .wf-node')).toHaveCount(3)
    await page.getByRole('button', { name: '运行', exact: true }).click()
    await page.getByRole('button', { name: '试运行草稿' }).click()
    await expect(page.getByRole('heading', { name: '最终输出' })).toBeVisible()
    await expect(page.locator('.wf-runview')).toContainText(/2,\s*4,\s*6/)
    await shot(page, info, '32-workflow-editor')
    page.once('dialog', (d) => d.accept('浏览器验收：代码 + 结束'))
    await page.getByRole('button', { name: '保存', exact: true }).click()
    await expect(page.locator('.wf-title')).toContainText('v2')
    await tab(page, '版本')
    await expect(page.getByText('浏览器验收：代码 + 结束')).toBeVisible()
    await shot(page, info, '33-workflow-versions')
    await tab(page, '触发方式')
    await page.getByRole('button', { name: '开启 Webhook' }).click()
    await expect(page.locator('.wf-token')).toContainText('whk_')
    await shot(page, info, '34-workflow-triggers', [page.locator('.wf-token'), page.locator('.wf-curl')])
  })

  await test.step('评测调优：提示词版本对比、检索方式、切分策略、实验记录', async () => {
    await open(page, 'eval', '评测与调优')
    // 一次最多对比 4 个版本。真实模型下只评测生效版本 v4（版本对比在接口验收里已经做过，避免重复花费），
    // 模拟模型下对比 v2、v4 和刚才新增的版本。
    const keep = (name: string) => (REAL ? name === 'v4' : name === 'v2' || name === 'v4' || name.startsWith('e2e'))
    for (const box of await page.locator('label.check').filter({ has: page.locator('input[type=checkbox]') }).all()) {
      const name = (await box.innerText()).trim()
      if (/^v\d+$|^e2e/.test(name) && !keep(name)) await box.locator('input').uncheck()
    }
    await page.getByRole('button', { name: '开始评测' }).click()
    await expect(page.getByRole('heading', { name: '逐条结果' })).toBeVisible({ timeout: REAL ? 15 * 60_000 : 120_000 })
    await shot(page, info, '40-eval-prompt')
    await tab(page, '检索方式')
    await page.getByRole('button', { name: '开始评测' }).click()
    await expect(page.getByRole('button', { name: '开始评测' })).toBeEnabled({ timeout: REAL ? 10 * 60_000 : 120_000 })
    await shot(page, info, '41-eval-retrieval')
    await tab(page, '切分策略')
    await shot(page, info, '42-eval-chunking')
    await tab(page, '实验记录')
    await expect(page.locator('main table tbody tr').first()).toBeVisible()
    await shot(page, info, '43-eval-history')
  })

  await test.step('LangChain · LlamaIndex', async () => {
    await open(page, 'frameworks', 'LangChain · LlamaIndex')
    const offline = page.getByRole('heading', { name: /框架服务(未启用|连不上)/ })
    if (await offline.isVisible().catch(() => false)) {
      await shot(page, info, '50-frameworks-offline')
      expect.soft(false, '框架服务没有在线').toBe(true)
      return
    }
    // 前面上传过另一份差旅制度（金额不同），这里换一个不冲突的问题
    await page.getByLabel('问题').fill('VPN 密码输错几次会被锁定？')
    await page.getByRole('button', { name: '提问' }).click()
    await expect(page.getByRole('heading', { name: '回答' })).toBeVisible()
    await expect.soft(page.locator('.bubble').first()).toContainText('5')
    await shot(page, info, '50-frameworks-agent')
    await tab(page, 'LlamaIndex 问答')
    await shot(page, info, '51-frameworks-query')
    await tab(page, '检索器对比')
    await shot(page, info, '52-frameworks-eval')
    await tab(page, '本地索引')
    await shot(page, info, '53-frameworks-index')
  })

  await test.step('运行监控、成员、审计', async () => {
    await open(page, 'observe', '运行监控')
    await expect(page.locator('main table tbody tr').first()).toBeVisible()
    await page.locator('main table tbody tr').first().click()
    await shot(page, info, '60-observe')
    await open(page, 'members', '成员')
    await shot(page, info, '61-members')
    await open(page, 'audit', '审计日志')
    await expect(page.locator('main table tbody tr').first()).toBeVisible()
    await page.getByLabel('搜索操作记录').fill('__没有这个关键词__')
    await expect(page.getByText('没有符合条件的记录')).toBeVisible()
    await page.getByLabel('搜索操作记录').fill('')
    await expect(page.locator('main table tbody tr').first()).toBeVisible()
    const csv = page.waitForEvent('download')
    await page.getByRole('button', { name: '导出 CSV' }).click()
    expect((await csv).suggestedFilename()).toMatch(/\.csv$/)
    await shot(page, info, '62-audit')
  })

  await test.step('平台管理和账号设置', async () => {
    await open(page, 'admin', '平台管理')
    const tabs: [string, string][] = [['用户', 'users'], ['工作空间', 'workspaces'], ['模型', 'model'], ['连接器', 'connectors'], ['运维', 'ops'], ['平台审计', 'audit']]
    for (const [name, file] of tabs) {
      await tab(page, name)
      await page.waitForTimeout(300)
      // 截图会公开在 CI 日志里：用真实模型时把模型页的接口地址、模型名和密钥尾号都遮住
      const mask = file === 'model' && process.env.E2E_REAL_MODEL ? [page.locator('main input'), page.locator('main code')] : []
      await shot(page, info, `70-admin-${file}`, mask)
    }
    await open(page, 'account', '账号设置')
    await shot(page, info, '80-account')
  })

  expect(errors, errors.join('\n')).toEqual([])
})
