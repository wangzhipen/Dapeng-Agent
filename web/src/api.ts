// 与 Go 后端通信。设置了 AUTH_TOKEN 时，令牌保存在浏览器本地。
const TOKEN_KEY = 'dapeng-token'

export function getToken(): string {
  return localStorage.getItem(TOKEN_KEY) ?? ''
}
export function setToken(t: string) {
  localStorage.setItem(TOKEN_KEY, t)
}

export class ApiError extends Error {
  status: number
  constructor(status: number, message: string) {
    super(message)
    this.status = status
  }
}

function headers(json = true): HeadersInit {
  const h: Record<string, string> = {}
  if (json) h['Content-Type'] = 'application/json'
  const t = getToken()
  if (t) h['Authorization'] = 'Bearer ' + t
  return h
}

async function handle<T>(res: Response): Promise<T> {
  if (!res.ok) {
    let msg = res.statusText
    try {
      msg = (await res.json()).error ?? msg
    } catch {
      /* 非 JSON 错误 */
    }
    if (res.status === 401) window.dispatchEvent(new Event('dapeng-unauthorized'))
    throw new ApiError(res.status, msg)
  }
  return res.json() as Promise<T>
}

export const api = {
  get: <T>(path: string) => fetch(path, { headers: headers(false) }).then((r) => handle<T>(r)),
  post: <T>(path: string, body: unknown) =>
    fetch(path, { method: 'POST', headers: headers(), body: JSON.stringify(body) }).then((r) => handle<T>(r)),
  del: <T>(path: string) => fetch(path, { method: 'DELETE', headers: headers(false) }).then((r) => handle<T>(r)),
  upload: <T>(path: string, form: FormData) =>
    fetch(path, { method: 'POST', headers: headers(false), body: form }).then((r) => handle<T>(r)),
}

// 读取 SSE 流（POST 请求不能用 EventSource，所以手动解析）
export async function stream(path: string, body: unknown, onEvent: (e: AgentEvent) => void, signal?: AbortSignal) {
  const res = await fetch(path, { method: 'POST', headers: headers(), body: JSON.stringify(body), signal })
  if (!res.ok || !res.body) {
    await handle(res)
    return
  }
  const reader = res.body.getReader()
  const decoder = new TextDecoder()
  let buf = ''
  for (;;) {
    const { value, done } = await reader.read()
    if (done) break
    buf += decoder.decode(value, { stream: true })
    let idx
    while ((idx = buf.indexOf('\n\n')) >= 0) {
      const chunk = buf.slice(0, idx)
      buf = buf.slice(idx + 2)
      for (const line of chunk.split('\n')) {
        if (line.startsWith('data: ')) {
          try {
            onEvent(JSON.parse(line.slice(6)))
          } catch {
            /* 忽略不完整的行 */
          }
        }
      }
    }
  }
}

// ---- 类型 ----
export interface Info {
  mock: boolean
  model: string
  kb: { store: string; embedder: string; documents?: number; chunks?: number; [k: string]: unknown }
  connectors: string[]
  tools: number
  agents: number
  workflows: number
  timezone: string
}
export interface Profile {
  id: string
  name: string
  description: string
  prompt: string
  tools: string[]
  examples: string[]
}
export interface Hit {
  n: number
  docId: string
  title: string
  source: string
  heading?: string
  text: string
  score: number
  vector: number
  keyword: number
}
export interface AgentEvent {
  type: 'start' | 'delta' | 'tool_call' | 'tool_result' | 'confirm' | 'citations' | 'done' | 'error'
  runId: string
  data?: any
}
export interface ToolInfo {
  name: string
  description: string
  risk: 'read' | 'write' | 'danger'
  connector: string
}
export interface Doc {
  id: string
  title: string
  source: string
  tags?: string[]
  chunks: number
  runes: number
  createdAt: string
}
export interface PromptVersion {
  version: string
  note: string
  system: string
  user?: string
  createdAt?: string
}
export interface PromptTemplate {
  id: string
  name: string
  description: string
  active: string
  versions: PromptVersion[]
}
export interface WorkflowDef {
  id: string
  name: string
  description: string
  inputs: { name: string; description: string; required: boolean; default?: string }[]
  steps: { id: string; name: string; type: string; tool?: string }[]
  schedule?: string
}
export interface StepResult {
  id: string
  name: string
  type: string
  status: string
  input?: unknown
  output?: unknown
  error?: string
  durationMs: number
}
export interface WorkflowRun {
  id: string
  workflow: string
  status: string
  inputs: Record<string, string>
  steps: StepResult[]
  output?: unknown
  error?: string
  trigger: string
  approval?: string
  createdAt: string
}
export interface Job {
  workflow: string
  schedule: string
  nextRun: string
  lastRun?: string
  lastError?: string
}
export interface EvalCase {
  id: string
  agent: string
  question: string
  expect: { tool?: string; keywords?: string[]; sources?: string[]; citation?: boolean; refuse?: boolean }
}
export interface CaseResult {
  id: string
  question: string
  answer: string
  tools: string[]
  sources: string[]
  checks: Record<string, number>
  score: number
  pass: boolean
  error?: string
  tokens: number
  durationMs: number
}
export interface EvalSummary {
  promptVersion: string
  model: string
  cases: number
  passRate: number
  avgScore: number
  metrics: Record<string, number>
  avgLatencyMs: number
  avgTokens: number
  results: CaseResult[]
}
export interface RetrievalResult {
  mode: string
  recallAtK: number
  mrr: number
  k: number
}
export interface TraceStep {
  type: string
  name: string
  input?: string
  output?: string
  error?: string
  tokens?: number
  durationMs: number
  risk?: string
}
export interface TraceRecord {
  id: string
  kind: string
  agent: string
  promptVersion?: string
  model: string
  question: string
  answer: string
  status: string
  error?: string
  steps: TraceStep[]
  tokens: number
  durationMs: number
  citations: number
  feedback: number
  startedAt: string
}
export interface Metrics {
  runs: number
  successRate: number
  avgLatencyMs: number
  p95LatencyMs: number
  avgTokens: number
  totalTokens: number
  withCitationRate: number
  feedbackCount: number
  positiveRate: number
  tools: { name: string; calls: number; errors: number; avgMs: number }[]
  byAgent: Record<string, number>
}

export const pct = (v: number) => `${Math.round((v ?? 0) * 100)}%`
export const fmtTime = (s?: string) => (s ? new Date(s).toLocaleString('zh-CN', { hour12: false }) : '-')
