// 与 Go 后端通信。浏览器用登录后的 HttpOnly Cookie 认证；当前工作空间放在 X-Workspace 头里。
const WS_KEY = 'dapeng-workspace'

export function getWorkspace(): string {
  return localStorage.getItem(WS_KEY) ?? ''
}
export function setWorkspace(id: string) {
  localStorage.setItem(WS_KEY, id)
}

export class ApiError extends Error {
  status: number
  code?: string
  constructor(status: number, message: string, code?: string) {
    super(message)
    this.status = status
    this.code = code
  }
}

function headers(json = true): HeadersInit {
  // X-Dapeng-Client：服务端用它防止跨站请求伪造，所有请求都带上
  const h: Record<string, string> = { 'X-Dapeng-Client': 'web' }
  if (json) h['Content-Type'] = 'application/json'
  const ws = getWorkspace()
  if (ws) h['X-Workspace'] = ws
  return h
}

async function handle<T>(res: Response): Promise<T> {
  if (!res.ok) {
    let msg = res.statusText
    let code: string | undefined
    try {
      const body = await res.json()
      msg = body.error ?? msg
      code = body.code
    } catch {
      /* 非 JSON 错误 */
    }
    if (res.status === 401) window.dispatchEvent(new Event('dapeng-unauthorized'))
    if (code === 'must_change_password') window.dispatchEvent(new Event('dapeng-must-change-password'))
    if (res.status >= 500) msg = msg || '服务器出错了，请稍后再试'
    throw new ApiError(res.status, msg, code)
  }
  return res.json() as Promise<T>
}

function send<T>(method: string, path: string, body?: unknown): Promise<T> {
  return fetch(path, {
    method,
    headers: headers(body !== undefined),
    body: body === undefined ? undefined : JSON.stringify(body),
  }).then((r) => handle<T>(r), networkError)
}

function networkError(): never {
  throw new ApiError(0, '连不上服务器，请检查网络或服务是否在运行')
}

export const api = {
  get: <T>(path: string) => send<T>('GET', path),
  post: <T>(path: string, body: unknown = {}) => send<T>('POST', path, body),
  patch: <T>(path: string, body: unknown) => send<T>('PATCH', path, body),
  put: <T>(path: string, body: unknown) => send<T>('PUT', path, body),
  del: <T>(path: string) => send<T>('DELETE', path),
  upload: <T>(path: string, form: FormData) =>
    fetch(path, { method: 'POST', headers: headers(false), body: form }).then((r) => handle<T>(r), networkError),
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
  workspace: string
  role: Role
  storage: string
  embedFallback?: boolean
  reindexing?: boolean
  /** LangChain / LlamaIndex 服务（agent-py）是否在线；不在线时侧栏不显示这个页面 */
  frameworks?: boolean
}

// ---- 平台配置 ----
export interface ModelSettings {
  provider: string
  baseUrl: string
  model: string
  embedModel: string
  embedBaseUrl: string
  embedDim: number
  rerankModel?: string
  rerankBaseUrl?: string
  updatedAt?: string
  updatedBy?: string
  apiKeyHint: string
  embedApiKeyHint: string
  rerankApiKeyHint: string
  source: 'ui' | 'env'
  running: string
  runningEmbedder: string
  embedPending: boolean
  embedFallback?: string
  reindex?: ReindexProgress
  providers: Record<string, string>
}
export interface ReindexProgress {
  running: boolean
  embedder: string
  workspaces: number
  done: number
  documents: number
  errors?: string[]
  startedAt: string
  finishedAt?: string
}
export interface ModelCheck {
  ok: boolean
  reply?: string
  latencyMs: number
  error?: string
  embedOk: boolean
  embedDim?: number
  embedError?: string
  rerankOk: boolean
  rerankError?: string
}
export interface ConnectorStatus {
  name: string
  description: string
  source: 'file' | 'ui' | 'sql'
  baseUrl?: string
  disabled: boolean
  loaded: boolean
  reason?: string
  tools: string[]
  spec?: string
  updatedAt?: string
  updatedBy?: string
}
export interface ConnectorVar {
  name: string
  secret: boolean
  value?: string
  hint?: string
  updatedAt: string
  updatedBy: string
}
export interface ConnectorsBody {
  connectors: ConnectorStatus[]
  vars: ConnectorVar[]
  example: string
}
export interface ConnectorCheck {
  ok: boolean
  tool?: string
  latencyMs: number
  result?: string
  error?: string
}

// ---- 账号与权限 ----
export type Role = 'viewer' | 'member' | 'admin'
export const roleName: Record<Role, string> = { viewer: '只读', member: '成员', admin: '管理员' }
const roleRank: Record<Role, number> = { viewer: 1, member: 2, admin: 3 }
export const atLeast = (r: Role | undefined, min: Role) => !!r && roleRank[r] >= roleRank[min]

export interface User {
  id: string
  email: string
  name: string
  superAdmin: boolean
  disabled: boolean
  mustChangePassword: boolean
  createdAt: string
  lastLoginAt?: string
}
export interface Workspace {
  id: string
  name: string
  description?: string
  createdAt: string
}
export interface MyWorkspace extends Workspace {
  role: Role
}
export interface Me {
  user: User
  via: string
  workspaces: MyWorkspace[]
  defaultWorkspace: string
}
export interface MemberInfo extends User {
  role: Role
  addedAt: string
}
export interface AdminUser extends User {
  workspaces?: MyWorkspace[]
}
export interface AdminWorkspace extends Workspace {
  members: number
}
export interface APIKey {
  id: string
  name: string
  prefix: string
  createdAt: string
  lastUsedAt?: string
}
export interface AuditEntry {
  id: string
  time: string
  workspace: string
  actorId: string
  actor: string
  action: string
  target?: string
  detail?: string
  result: 'ok' | 'failed' | 'denied'
  ip?: string
}
export interface Profile {
  id: string
  name: string
  description: string
  prompt: string
  tools: string[]
  examples: string[]
  knowledge?: string[] // 知识范围：只检索这些分类的文档；为空表示整个知识库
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
  rerank?: number
}
export interface ChunkOptions {
  strategy: string
  maxRunes: number
  overlap: number
}
export const chunkLabel = (c?: ChunkOptions) => (c ? `${c.strategy}/${c.maxRunes}/${c.overlap}` : '-')
export interface KBConfig {
  chunk: ChunkOptions
  mode: string
  topK: number
  rerank: string
  candidates: number
  minScore: number
  queryRewrite?: string
  contextWindow?: number
  updatedAt?: string
  updatedBy?: string
}
export interface KBConfigView extends KBConfig {
  strategies: string[]
  rerankModes: string[]
  rewriteModes?: string[]
  apiRerank?: string
  chatModel: string
  embedder: string
  store: string
  docsWithoutSource: number
}
export interface ReindexResult {
  chunk: ChunkOptions
  rebuilt: string[]
  missing: string[]
  chunks: number
}
export interface SearchStage {
  name: string
  ms: number
  count: number
}
export interface TraceEntry {
  chunkId: string
  docId: string
  title: string
  source: string
  heading?: string
  text: string
  vectorRank: number
  vector: number
  keywordRank: number
  bm25: number
  rrf: number
  fusionRank: number
  coverage: number
  score: number
  rerankRank: number
  rerank?: number
  finalRank: number
  dropped?: string
  matched: string[]
}
export interface SearchTrace {
  query: string
  rewrite?: string
  rewrittenQueries?: string[]
  rewriteError?: string
  contextWindow?: number
  tokens: string[]
  mode: string
  topK: number
  recall: number
  minScore: number
  rerank: string
  reranker?: string
  rerankError?: string
  embedder: string
  store: string
  stages: SearchStage[]
  candidates: TraceEntry[]
}
export interface ChunkPiece {
  heading?: string
  text: string
  runes: number
}
export interface ChunkPreview {
  chunk: ChunkOptions
  pieces: ChunkPiece[]
  count: number
  avgRunes: number
  maxRunes: number
  minRunes: number
  sourceRunes: number
}
export interface DocChunk {
  id: string
  index: number
  heading: string
  text: string
}
export interface AgentEvent {
  type: 'start' | 'thinking' | 'delta' | 'tool_call' | 'tool_result' | 'confirm' | 'citations' | 'done' | 'error'
  runId: string
  data?: any
}
export interface ToolInfo {
  name: string
  description: string
  risk: 'read' | 'write' | 'danger'
  connector: string
  parameters?: { properties?: Record<string, { description?: string; enum?: string[] }> }
}
export interface Doc {
  id: string
  title: string
  source: string
  tags?: string[]
  chunks: number
  runes: number
  createdAt: string
  redacted?: number // 这次导入自动遮盖的疑似密码、密钥处数
  access?: DocAccess // 可见范围；没有时空间里所有人可见
  topics?: string[] // 全部分类：目录 + 导入标签 + 管理员补充的
  extraTopics?: string[] // 管理员补充的分类
}
/** 文档可见范围：满足任一条件即可看到——角色不低于 minRole、邮箱在 users 里、是空间管理员 */
export interface DocAccess {
  minRole?: '' | 'member' | 'admin'
  users?: string[]
  updatedBy?: string
  updatedAt?: string
}
export function accessLabel(a?: DocAccess): string {
  if (!a || (!a.minRole && !a.users?.length)) return '所有人'
  const parts = [a.minRole === 'admin' ? '仅管理员' : a.minRole === 'member' ? '成员及以上' : '仅管理员']
  if (a.users?.length) parts.push(`另有 ${a.users.length} 人`)
  return parts.join(' · ')
}
export interface PromptVersion {
  version: string
  note: string
  system: string
  user?: string
  createdAt?: string
  builtin?: boolean
}
export interface PromptTemplate {
  id: string
  name: string
  description: string
  active: string
  versions: PromptVersion[]
  recommended?: string
}
export interface WorkflowInput {
  name: string
  description: string
  required: boolean
  default?: string
}
export interface TriggeredWorkflow {
  runId: string
  workflow: string
  workflowName: string
  status: string
}
export interface WorkflowStep {
  id: string
  name?: string
  type: string
  tool?: string
  args?: Record<string, unknown>
  autoApprove?: boolean
  query?: string
  topK?: number
  topics?: string[]
  mode?: string
  rerank?: string
  rewrite?: string
  contextWindow?: number
  prompt?: string
  promptVersion?: string
  vars?: Record<string, unknown>
  json?: boolean
  agent?: string
  question?: string
  if?: string
  then?: string
  else?: string
  message?: string
  /** notify 节点：通知渠道 ID 和标题（正文用 message） */
  channel?: string
  title?: string
  next?: string
  method?: string
  url?: string
  headers?: Record<string, string>
  body?: unknown
  timeout?: number
  code?: string
  items?: string
  maxItems?: number
  do?: WorkflowStep
  output?: string
  position?: { x: number; y: number }
  continueOnError?: boolean
}
export interface WorkflowDef {
  id: string
  name: string
  description: string
  inputs: WorkflowInput[]
  steps: WorkflowStep[]
  output?: string
  schedule?: string
  scheduleInputs?: Record<string, string>
  onTool?: string
  onToolInputs?: Record<string, string>
  category?: string
  version?: number
  updatedAt?: string
  updatedBy?: string
  note?: string
  builtin?: boolean
  customized?: boolean
  webhook?: boolean
}
export interface WorkflowVersion {
  version: number
  note?: string
  updatedBy?: string
  updatedAt?: string
  steps: number
}
export interface DebugResult extends StepResult {
  next?: string
  note?: string
}
export interface AgentProfile {
  id: string
  name: string
  description: string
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
  current?: string
  partial?: string
  /** 服务重启后自动续跑的次数 */
  resumed?: number
  createdAt: string
  finishedAt?: string
  version?: number
  test?: boolean
  definition?: WorkflowDef
}
export interface Job {
  workspace?: string
  workflow: string
  name?: string
  schedule: string
  nextRun: string
  lastRun?: string
  lastAt?: string
  lastError?: string
  error?: string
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
  unverified?: string[]
  verdict?: { score: number; reason?: string; issues?: string[]; error?: string }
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
export interface CaseRecall {
  id: string
  question: string
  expected: string[]
  rank: number
  evidence: number
  got: string[]
}
export interface RetrievalResult {
  label: string
  mode: string
  rerank: string
  k: number
  cases: number
  recallAtK: number
  hitAt1: number
  mrr: number
  evidenceRecall: number
  evidenceCases: number
  avgLatencyMs: number
  error?: string
  perCase: CaseRecall[]
}
export interface ChunkingResult extends RetrievalResult {
  chunk: ChunkOptions
  chunks: number
  avgRunes: number
  buildMs: number
}
export interface EvalSet {
  name: string
  cases: number
  retrievalCases: number
}
export type ExperimentKind = 'prompt' | 'retrieval' | 'chunking'
export interface Experiment {
  id: string
  kind: ExperimentKind
  createdAt: string
  actor: string
  set: string
  model: string
  embedder?: string
  prompt?: string
  note?: string
  labels: string[]
  best?: string
  bestValue: number
  metric?: string
  prompts?: EvalSummary[]
  retrieval?: RetrievalResult[]
  chunking?: ChunkingResult[]
  markdown?: string
}
export interface DiffLine {
  op: ' ' | '+' | '-'
  text: string
}
export interface VersionDiff {
  from: string
  to: string
  system: DiffLine[]
  user: DiffLine[]
  added: number
  removed: number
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
  truncated?: boolean
  runs: number
  successRate: number
  finished?: number
  pending?: number
  declined?: number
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
// hasTime 判断后端给的时间是否有效：Go 的零值时间（0001-01-01）表示没有时间，例如内置的提示词版本
export const hasTime = (s?: string) => !!s && !s.startsWith('0001-01-01') && !Number.isNaN(Date.parse(s))
export const fmtTime = (s?: string) => (hasTime(s) ? new Date(s!).toLocaleString('zh-CN', { hour12: false }) : '-')

// LangChain / LlamaIndex Python 服务（经 Go 后端 /api/frameworks/* 转发）
export interface FrameworksStatus {
  configured: boolean
  online?: boolean
  error?: string
  info?: {
    version: string
    frameworks: Record<string, string>
    models: { llm: string; embedding: string; mode: 'real' | 'mock' }
  }
}
export interface FwCitation {
  n: number
  title: string
  source: string
  heading?: string
  text: string
  score: number
}
export interface FwStep {
  type: string
  tool: string
  args: Record<string, unknown>
  result?: string
  error?: string
}
export interface FwAgentRun {
  framework: 'langchain'
  runId?: string
  status?: string
  answer: string
  reasoning?: string
  agent: string
  prompt: string
  promptVersion: string
  steps: FwStep[]
  citations: FwCitation[]
  skippedTools: string[]
  unverified?: string[]
  usage: { inputTokens: number; outputTokens: number }
  durationMs: number
}
export interface FwRetriever {
  engine: 'backend' | 'local'
  mode?: string
  rerank?: string
  rewrite?: string
  contextWindow?: number
  splitter?: string
  chunkSize?: number
  chunkOverlap?: number
}
export interface FwQuery {
  framework: 'llamaindex'
  answer: string
  citations: FwCitation[]
  retriever: string
  durationMs: number
}
export interface FwEvalReport {
  k: number
  set: string
  embedding: string
  best: string
  markdown: string
  results: (Omit<RetrievalResult, 'mode' | 'rerank' | 'evidenceRecall'> & { evidenceRecall: number | null })[]
}
export interface FwIndexMeta {
  label: string
  documents: number
  nodes: number
  embedding: string
  builtMs: number
  builtAt: string
  loadedFrom?: string
}
export interface FwDocuments {
  index: FwIndexMeta
  documents: { source: string; title: string; nodes: number }[]
}

// 运维状态（平台管理 → 运维）
export interface OpsStatus {
  version: string
  storage: 'postgres' | 'file'
  migrations: { component: string; version: number; name: string; appliedAt: string }[] | null
  config: {
    backupDir: string
    backupInterval: number // 纳秒
    backupKeep: number
    retentionDays: number
    auditRetentionDays: number
    rateLimitChat: number
    rateLimitApi: number
    rateLimitLogin: number
    offsiteKeep: number
    offsiteAt?: string
  }
  backups: { name: string; bytes: number; createdAt: string }[] | null
  offsite?: { name: string; bytes: number; createdAt: string }[]
  offsiteError?: string
  lastBackup?: {
    at: string
    ok: boolean
    error?: string
    stats: { file?: string; bytes?: number; counts: Record<string, number>; took: number }
    offsite?: { ok: boolean; key?: string; error?: string; pruned?: number }
  }
  backingUp: boolean
  lastPrune?: { at: string; deleted: Record<string, number>; error?: string }
  metricsEnabled: boolean
}

export function fmtBytes(n: number): string {
  if (n < 1024) return `${n} B`
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`
  if (n < 1024 * 1024 * 1024) return `${(n / 1024 / 1024).toFixed(1)} MB`
  return `${(n / 1024 / 1024 / 1024).toFixed(2)} GB`
}

// 对话记录（每个人在每个空间里各自保存）
export interface Conversation {
  id: string
  title: string
  agent: string
  pinned?: boolean
  createdAt: string
  updatedAt: string
  count: number
  preview?: string
  messages?: unknown[]
}

// 下载需要登录态的文件（导出报告、对话等）。
export async function download(path: string, fallbackName: string) {
  const res = await fetch(path, { headers: headers(false) })
  if (!res.ok) await handle(res)
  const disp = res.headers.get('Content-Disposition') ?? ''
  const m = /filename\*=UTF-8''([^;]+)/.exec(disp)
  const plain = /filename="([^"]+)"/.exec(disp)
  const name = m ? decodeURIComponent(m[1]) : plain ? plain[1] : fallbackName
  const url = URL.createObjectURL(await res.blob())
  const a = document.createElement('a')
  a.href = url
  a.download = name
  a.click()
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}

// 相对时间：刚刚 / 5 分钟前 / 今天 14:20 / 12-03
export function relTime(s: string): string {
  const d = new Date(s)
  const diff = (Date.now() - d.getTime()) / 1000
  if (diff < 60) return '刚刚'
  if (diff < 3600) return `${Math.floor(diff / 60)} 分钟前`
  const today = new Date()
  const hm = d.toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit', hour12: false })
  if (d.toDateString() === today.toDateString()) return `今天 ${hm}`
  const y = new Date(today.getTime() - 86400_000)
  if (d.toDateString() === y.toDateString()) return `昨天 ${hm}`
  const md = `${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`
  return d.getFullYear() === today.getFullYear() ? md : `${d.getFullYear()}-${md}`
}

// ---- 消息通知 ----
export type NotifyType = 'wecom' | 'dingtalk' | 'feishu' | 'webhook'
export type NotifyEvent = 'approval' | 'failed' | 'succeeded'
export interface NotifyChannel {
  id: string
  name: string
  type: NotifyType
  enabled: boolean
  events: NotifyEvent[] | null
  workflows?: string[]
  urlHint?: string
  hasSecret: boolean
  updatedBy?: string
  updatedAt: string
  lastAt?: string
  lastError?: string
}
export const NOTIFY_TYPES: Record<NotifyType, { name: string; hint: string; secret: string }> = {
  wecom: { name: '企业微信群机器人', hint: '群设置 → 群机器人 → 添加，复制 Webhook 地址（https://qyapi.weixin.qq.com/…）', secret: '' },
  dingtalk: { name: '钉钉群机器人', hint: '群设置 → 机器人 → 自定义，安全设置选「加签」，复制 Webhook 地址和加签密钥', secret: '加签密钥（SEC 开头）' },
  feishu: { name: '飞书群机器人', hint: '群设置 → 群机器人 → 自定义机器人，复制 Webhook 地址；开启「签名校验」时填密钥', secret: '签名校验密钥' },
  webhook: { name: '通用 Webhook', hint: '以 JSON POST 到你的地址（title、text、link、event、workflow、runId）', secret: '签名密钥（可选，请求头 X-Dapeng-Signature: sha256=…）' },
}
export const NOTIFY_EVENTS: Record<NotifyEvent, string> = {
  approval: '工作流等待审批',
  failed: '工作流运行失败',
  succeeded: '工作流运行完成（附结果，适合日报）',
}
