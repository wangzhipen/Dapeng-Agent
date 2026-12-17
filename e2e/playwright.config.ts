import { defineConfig, devices } from '@playwright/test'

// 被测服务的地址；CI 里先启动 dapeng-agent serve，再跑这里的测试。
const baseURL = process.env.E2E_BASE_URL ?? 'http://127.0.0.1:8080'
// 真实模型比演示模式慢得多，验收时把超时放宽。
const slow = process.env.E2E_REAL_MODEL === '1'

export default defineConfig({
  testDir: './tests',
  fullyParallel: false,
  workers: 1,
  retries: 0,
  timeout: (slow ? 20 : 5) * 60_000,
  expect: { timeout: slow ? 120_000 : 20_000 },
  reporter: [['list'], ['html', { open: 'never', outputFolder: 'report' }], ['json', { outputFile: 'report/results.json' }]],
  outputDir: 'test-results',
  use: {
    baseURL,
    locale: 'zh-CN',
    timezoneId: 'Asia/Shanghai',
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
    actionTimeout: 15_000,
  },
  projects: [
    { name: 'desktop', testIgnore: /mobile\.spec\.ts/, use: { ...devices['Desktop Chrome'], viewport: { width: 1440, height: 900 } } },
    { name: 'mobile', use: { ...devices['Pixel 7'] }, testMatch: /mobile\.spec\.ts/ },
  ],
})
