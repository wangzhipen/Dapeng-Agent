import { useEffect, useRef, useState } from 'react'
import {
  api,
  atLeast,
  stream,
  type AgentEvent,
  type FrameworksStatus,
  type FwCitation,
  type FwDocuments,
  type FwEvalReport,
  type FwIndexMeta,
  type FwRetriever,
  type Profile,
  type RetrievalResult,
  type TriggeredWorkflow,
} from '../api'
import { useSession } from '../session'
import Markdown, { plainText } from '../Markdown'
import { MODE_NAME, RERANK_NAME, REWRITE_NAME, WINDOW_NAME, errText } from './knowledge/shared'
import { MissTable, RetrievalTable } from './eval/results'
import { Icon } from '../ui'

// LangChain / LlamaIndex 页面：调用独立的 Python 服务（agent-py），由 Go 后端转发并做鉴权。
// 支持 LangGraph 流式多轮对话与写操作 Human-in-the-Loop 人工确认（只读成员不可确认写操作），
// 以及 LlamaIndex 同步/流式问答（支持 Go 后端混合检索与本地向量/混合索引）。

const TABS = [
  ['agent', 'LangChain 智能体'],
  ['query', 'LlamaIndex 问答'],
  ['eval', '检索器对比'],
  ['index', '本地索引'],
] as const
type Tab = (typeof TABS)[number][0]

const SPLITTER_NAME: Record<string, string> = { sentence: '按句切分（SentenceSplitter）', markdown: '按标题切分（MarkdownNodeParser）' }
const RISK_LABEL: Record<string, string> = { read: '只读', write: '写操作', danger: '高危' }

export default function FrameworksPage() {
  const role = useSession().role
  const [status, setStatus] = useState<FrameworksStatus | null>(null)
  const [err, setErr] = useState('')
  const [tab, setTab] = useState<Tab>('agent')

  const load = () => {
    setErr('')
    api.get<FrameworksStatus>('/api/frameworks/status').then(setStatus, (e) => setErr(errText(e)))
  }
  useEffect(load, [])

  return (
    <div className="page">
      <header className="page-head">
        <div className="page-title">
          <span className="page-icon"><Icon name="layers" size={18} /></span>
          <div>
            <h2>LangChain · LlamaIndex</h2>
            <p className="muted">
              同一套知识库、提示词与权限体系：支持 LangGraph 多轮流式智能体（含写操作人工确认与查重）和 LlamaIndex 流式问答（Go 混合检索 / 本地混合索引），并可量化对比。
            </p>
          </div>
        </div>
        <button onClick={load}>刷新状态</button>
      </header>
      {err && <p className="error">{err}</p>}
      {status && <StatusCard s={status} />}
      {status?.online && (
        <>
          <div className="tabs">
            {TABS.map(([k, name]) => (
              <button key={k} className={tab === k ? 'active' : ''} onClick={() => setTab(k)}>{name}</button>
            ))}
          </div>
          {tab === 'agent' && <AgentTab canConfirm={atLeast(role, 'member')} />}
          {tab === 'query' && <QueryTab />}
          {tab === 'eval' && <EvalTab canRun={atLeast(role, 'member')} />}
          {tab === 'index' && <IndexTab canReindex={atLeast(role, 'admin')} />}
        </>
      )}
    </div>
  )
}

// 把连接错误翻译成一句人话，原始错误放在「技术细节」里
function fwHint(err?: string): string {
  const e = (err ?? '').toLowerCase()
  if (e.includes('no such host') || e.includes('server misbehaving') || e.includes('lookup')) return '找不到 agent-py 服务：服务没有启动，或者地址写错了。'
  if (e.includes('connection refused')) return 'agent-py 服务没有在监听：可能正在启动，或者已经退出。'
  if (e.includes('timeout') || e.includes('deadline')) return 'agent-py 服务响应超时：服务可能正忙或卡住了。'
  if (e.includes('401') || e.includes('403') || e.includes('token')) return '服务令牌不一致：Go 后端和 agent-py 的 PY_SERVICE_TOKEN 需要填同一个值。'
  return 'LangChain / LlamaIndex 服务（agent-py）连不上，其他功能不受影响。'
}

function StatusCard({ s }: { s: FrameworksStatus }) {
  if (!s.configured) {
    return (
      <section className="card">
        <h3>框架服务未启用</h3>
        <p className="muted small">
          部署 agent-py 服务后，在 Go 后端设置环境变量 PY_AGENT_URL（例如 http://agent-py:8090）并重启即可启用。
          用 docker compose 部署时已经默认配好。详见 docs/frameworks.md。
        </p>
      </section>
    )
  }
  if (!s.online) {
    return (
      <section className="card">
        <h3>框架服务暂时不可用</h3>
        <p className="small">{fwHint(s.error)}</p>
        <ul className="muted small">
          <li>Docker 部署：在服务器上执行 <code>docker compose ps agent-py</code> 看服务是否在运行，没有就执行 <code>docker compose up -d agent-py</code>。</li>
          <li>单独部署：确认 agent-py 已启动，且 Go 后端的 PY_AGENT_URL 指向的地址可以访问。</li>
          <li>服务刚启动时需要十几秒加载模型和索引，稍后点右上角「刷新状态」。</li>
        </ul>
        {s.error && (
          <details className="small">
            <summary className="muted">技术细节</summary>
            <pre>{s.error}</pre>
          </details>
        )}
      </section>
    )
  }
  const i = s.info!
  return (
    <section className="card">
      <div className="row between">
        <h3 style={{ margin: 0 }}>框架服务在线 <span className="chip ok">v{i.version}</span></h3>
        {i.models.mode === 'mock' && <span className="badge warn">演示模式：未配置真实模型，回答由规则模型生成</span>}
      </div>
      <div className="row small" style={{ marginTop: 8 }}>
        <span>对话模型：{i.models.llm}</span>
        <span className="muted">·</span>
        <span>向量模型：{i.models.embedding}</span>
      </div>
      <div className="row small muted" style={{ marginTop: 4 }}>
        {Object.entries(i.frameworks).map(([k, v]) => <span key={k} className="chip">{k} {v || '未安装'}</span>)}
      </div>
    </section>
  )
}

function Citations({ items }: { items: FwCitation[] }) {
  if (items.length === 0) return <p className="muted small">没有引用资料。</p>
  return (
    <div className="table-wrap">
      <table>
        <thead><tr><th>编号</th><th>来源</th><th>内容</th><th>分数</th></tr></thead>
        <tbody>
          {items.map((c) => (
            <tr key={c.n}>
              <td className="nowrap">[{c.n}]</td>
              <td className="small">{c.title || c.source}<div className="muted">{c.source}{c.heading ? ` · ${c.heading}` : ''}</div></td>
              <td className="clip small"><div>{plainText(c.text)}</div></td>
              <td className="small nowrap">{typeof c.score === 'number' ? c.score.toFixed(3) : '-'}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}

interface LcStep {
  id: string
  tool: string
  args?: Record<string, unknown>
  risk?: string
  result?: unknown
  error?: string
  rejected?: boolean
  triggeredWorkflows?: TriggeredWorkflow[]
}
interface LcPending {
  tool: string
  risk: string
  args: Record<string, unknown>
  summary: string
  similar?: { id: string; title: string; score: number; fields?: Record<string, unknown> }[]
}
interface LcTurn {
  question: string
  runId: string
  answer: string
  reasoning: string
  prompt: string
  promptVersion: string
  steps: LcStep[]
  citations: FwCitation[]
  skippedTools: string[]
  pending: LcPending | null
  unverified?: string[]
  tokens?: number
  durationMs?: number
  error?: string
  stopped?: boolean
}

function buildToolData(t: LcTurn): string | undefined {
  const parts = t.steps
    .filter((s) => s.result !== undefined && !s.error && !s.rejected)
    .map((s) => `${s.tool}(${JSON.stringify(s.args ?? {})}) → ${JSON.stringify(s.result)}`.slice(0, 1200))
  const text = parts.join('\n').slice(0, 2000)
  return text || undefined
}

function AgentTab({ canConfirm }: { canConfirm: boolean }) {
  const [agents, setAgents] = useState<Profile[]>([])
  const [agent, setAgent] = useState('')
  const [enableWrites, setEnableWrites] = useState(canConfirm)
  const [question, setQuestion] = useState('')
  const [turns, setTurns] = useState<LcTurn[]>([])
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const abortRef = useRef<AbortController | null>(null)

  useEffect(() => {
    api.get<Profile[]>('/api/agents').then((a) => {
      setAgents(a)
      if (a.length) setAgent(a[0].id)
    })
  }, [])
  const profile = agents.find((a) => a.id === agent)

  const applyEvent = (e: AgentEvent) => {
    setTurns((prev) => {
      if (prev.length === 0) return prev
      const list = [...prev]
      const cur = { ...list[list.length - 1] }
      if (e.runId) cur.runId = e.runId
      switch (e.type) {
        case 'start':
          cur.prompt = e.data?.prompt ?? cur.prompt
          cur.promptVersion = e.data?.promptVersion ?? cur.promptVersion
          cur.skippedTools = e.data?.skippedTools ?? cur.skippedTools
          break
        case 'thinking':
          cur.reasoning += String(e.data ?? '')
          break
        case 'delta':
          cur.answer += String(e.data ?? '')
          break
        case 'tool_call':
          cur.steps = [...cur.steps, { id: e.data.id, tool: e.data.tool, args: e.data.args, risk: e.data.risk }]
          break
        case 'tool_result':
          cur.steps = cur.steps.map((s) =>
            s.id === e.data.id
              ? { ...s, result: e.data.result, error: e.data.error, rejected: e.data.rejected, triggeredWorkflows: e.data.triggeredWorkflows ?? s.triggeredWorkflows }
              : s,
          )
          if (!cur.steps.some((s) => s.id === e.data.id)) {
            cur.steps = [...cur.steps, { id: e.data.id, tool: e.data.tool, result: e.data.result, error: e.data.error, rejected: e.data.rejected, triggeredWorkflows: e.data.triggeredWorkflows }]
          }
          break
        case 'citations':
          cur.citations = (e.data as FwCitation[]) ?? cur.citations
          break
        case 'confirm':
          cur.pending = e.data as LcPending
          break
        case 'done':
          cur.answer = e.data?.answer ?? cur.answer
          cur.reasoning = e.data?.reasoning ?? cur.reasoning
          cur.citations = e.data?.citations ?? cur.citations
          cur.skippedTools = e.data?.skippedTools ?? cur.skippedTools
          cur.unverified = e.data?.unverified ?? undefined
          cur.tokens = e.data?.tokens
          cur.durationMs = e.data?.durationMs
          cur.pending = null
          break
        case 'error':
          cur.error = String(e.data ?? '执行失败')
          cur.pending = null
          break
      }
      list[list.length - 1] = cur
      return list
    })
  }

  const runStream = async (fn: (signal: AbortSignal) => Promise<void>) => {
    const ctl = new AbortController()
    abortRef.current = ctl
    setBusy(true)
    setErr('')
    try {
      await fn(ctl.signal)
    } catch (e) {
      if (ctl.signal.aborted) {
        setTurns((prev) => {
          if (!prev.length) return prev
          const list = [...prev]
          list[list.length - 1] = { ...list[list.length - 1], stopped: true, pending: null }
          return list
        })
      } else {
        setErr(errText(e))
      }
    } finally {
      abortRef.current = null
      setBusy(false)
    }
  }

  const ask = async () => {
    const q = question.trim()
    if (!q || busy) return
    const history: { role: string; content: string; toolData?: string }[] = []
    for (const t of turns) {
      if (t.question) history.push({ role: 'user', content: t.question })
      if (t.answer && !t.pending) history.push({ role: 'assistant', content: t.answer, toolData: buildToolData(t) })
    }
    const blank: LcTurn = {
      question: q, runId: '', answer: '', reasoning: '', prompt: '', promptVersion: '',
      steps: [], citations: [], skippedTools: [], pending: null,
    }
    setTurns((prev) => [...prev, blank])
    setQuestion('')
    await runStream((signal) =>
      stream('/api/frameworks/agent_stream', { question: q, agent, history, enableWrites: canConfirm && enableWrites }, applyEvent, signal),
    )
  }

  const confirmWrite = async (t: LcTurn, approve: boolean) => {
    if (!t.runId || busy) return
    setTurns((prev) => prev.map((x) => (x === t ? { ...x, pending: null } : x)))
    await runStream((signal) =>
      stream('/api/frameworks/agent_confirm', { runId: t.runId, approve }, applyEvent, signal),
    )
  }

  const latest = turns[turns.length - 1] ?? null

  return (
    <>
      <section className="card">
        <div className="row between">
          <h3 style={{ margin: 0 }}>LangChain / LangGraph 智能体</h3>
          {turns.length > 0 && (
            <button onClick={() => !busy && setTurns([])} disabled={busy}>清空多轮记录（{turns.length}）</button>
          )}
        </div>
        <p className="muted small">
          基于 LangGraph StateGraph 显式状态机驱动：复用平台提示词与知识范围，支持多轮流式对话、思考过程展示、数字核对以及写操作 Human-in-the-Loop 人工确认。
        </p>
        <div className="inline-form">
          <label className="field">
            智能体
            <select value={agent} disabled={busy} onChange={(e) => { setAgent(e.target.value); setTurns([]) }}>
              {agents.map((a) => <option key={a.id} value={a.id}>{a.name}</option>)}
            </select>
          </label>
          <label className="field grow">
            问题
            <input
              value={question}
              maxLength={4000}
              placeholder="例如：出差住宿标准是多少？或：帮我创建工单：打印机卡纸"
              onChange={(e) => setQuestion(e.target.value)}
              onKeyDown={(e) => e.key === 'Enter' && question.trim() && !busy && ask()}
            />
          </label>
          {busy ? (
            <button className="stop" onClick={() => abortRef.current?.abort()}>停止</button>
          ) : (
            <button className="primary" onClick={ask} disabled={!question.trim()}>提问</button>
          )}
        </div>
        <div className="row small" style={{ marginTop: 6 }}>
          <label className="check">
            <input type="checkbox" checked={canConfirm && enableWrites} disabled={!canConfirm || busy} onChange={(e) => setEnableWrites(e.target.checked)} />
            允许写操作（执行前暂停并弹出人工确认卡片）
          </label>
          {!canConfirm && <span className="muted">只读成员仅可使用查询类工具</span>}
        </div>
        {profile && profile.examples.length > 0 && (
          <div className="row small" style={{ marginTop: 6 }}>
            <span className="muted">试试：</span>
            {profile.examples.slice(0, 4).map((x) => <button key={x} className="link" onClick={() => setQuestion(x)}>{x}</button>)}
          </div>
        )}
        {err && <p className="error">{err}</p>}
      </section>

      {turns.length > 1 && (
        <section className="card">
          <h4>历史轮次（前 {turns.length - 1} 轮）</h4>
          {turns.slice(0, -1).map((t, i) => (
            <details key={i} className="step">
              <summary>第 {i + 1} 轮：{t.question}</summary>
              <Markdown className="spaced" text={t.answer || '（无回答）'} />
            </details>
          ))}
        </section>
      )}

      {latest && (
        <section className="card">
          <div className="row between">
            <h3 style={{ margin: 0 }}>回答</h3>
            <span className="muted small">
              {latest.promptVersion && <>提示词 {latest.prompt} {latest.promptVersion}</>}
              {latest.durationMs !== undefined && <> · {latest.durationMs} ms</>}
              {latest.tokens ? <> · {latest.tokens} tokens</> : null}
            </span>
          </div>
          {latest.question && <p className="muted small" style={{ marginTop: 6 }}>问题：{latest.question}</p>}
          {latest.reasoning && (
            <details className="step" open={busy && !latest.answer}>
              <summary><span className="risk read">推理</span> 思考过程（{latest.reasoning.length} 字）</summary>
              <pre style={{ whiteSpace: 'pre-wrap' }}>{latest.reasoning}</pre>
            </details>
          )}
          {latest.answer ? (
            <Markdown className="bubble spaced" text={latest.answer} />
          ) : busy && !latest.pending ? (
            <div className="bubble spaced muted">思考中…</div>
          ) : null}
          {latest.pending && (
            <div className="confirm-card" style={{ marginTop: 10 }}>
              <div className="confirm-title">
                <span className={`risk ${latest.pending.risk}`}>{RISK_LABEL[latest.pending.risk] ?? latest.pending.risk}</span>
                LangGraph 等待你确认：{latest.pending.summary}
              </div>
              <table className="confirm-args">
                <tbody>
                  {Object.entries(latest.pending.args ?? {}).map(([k, v]) => (
                    <tr key={k}><th>{k}</th><td>{typeof v === 'string' ? v : JSON.stringify(v)}</td></tr>
                  ))}
                </tbody>
              </table>
              {(latest.pending.similar?.length ?? 0) > 0 && (
                <div className="confirm-similar" role="alert">
                  <b>可能重复：已有 {latest.pending.similar!.length} 条相似的未关闭记录</b>
                  <ul>
                    {latest.pending.similar!.map((x) => (
                      <li key={x.id}>
                        <code>{x.id}</code> {x.title} <small className="muted">· 相似度 {Math.round(x.score * 100)}%</small>
                      </li>
                    ))}
                  </ul>
                </div>
              )}
              <div className="row end">
                <button onClick={() => confirmWrite(latest, false)} disabled={busy || !canConfirm}>拒绝</button>
                <button className="primary" onClick={() => confirmWrite(latest, true)} disabled={busy || !canConfirm}>确认执行</button>
              </div>
            </div>
          )}
          {latest.steps.flatMap((s) => s.triggeredWorkflows ?? []).length > 0 && (
            <div className="notice small" style={{ marginTop: 8 }}>
              已自动联动工作流：
              {latest.steps.flatMap((s) => s.triggeredWorkflows ?? []).map((w) => (
                <span key={w.runId} style={{ marginRight: 8 }}>
                  <b>{w.workflowName || w.workflow}</b>（<code>{w.runId}</code>）
                </span>
              ))}
              <a href="#/workflows">前往工作流查看进度与审批 →</a>
            </div>
          )}
          {latest.unverified && latest.unverified.length > 0 && (
            <div className="notice warn small">请核对：回答中的 {latest.unverified.join('、')} 在引用资料和查询结果里没有找到原文</div>
          )}
          {latest.error && <p className="error">出错了：{latest.error}</p>}
          {latest.stopped && <p className="muted small">已停止生成</p>}
          {latest.skippedTools.length > 0 && (
            <p className="muted small">这些写工具未启用：{latest.skippedTools.join('、')}。勾选上方“允许写操作”即可在确认后执行。</p>
          )}
          <h4>工具调用（{latest.steps.length}）</h4>
          {latest.steps.length === 0 ? (
            <p className="muted small">这次没有调用工具。</p>
          ) : (
            latest.steps.map((s, i) => (
              <details key={s.id || i} className="step">
                <summary>
                  {i + 1}. {s.tool}{' '}
                  {s.rejected ? <span className="chip">已拒绝</span> : s.error ? <span className="chip bad">出错</span> : s.result !== undefined ? <span className="chip ok">完成</span> : <span className="chip">执行中…</span>}
                  <span className="muted small"> {JSON.stringify(s.args ?? {})}</span>
                </summary>
                {s.error && <p className="error small">{s.error}</p>}
                {s.result !== undefined && <pre>{typeof s.result === 'string' ? s.result : JSON.stringify(s.result, null, 2)}</pre>}
              </details>
            ))
          )}
          <h4>引用</h4>
          <Citations items={latest.citations} />
        </section>
      )}
    </>
  )
}

function RetrieverFields({ value, onChange, advanced }: { value: FwRetriever; onChange: (r: FwRetriever) => void; advanced?: boolean }) {
  const set = (p: Partial<FwRetriever>) => onChange({ ...value, ...p })
  return (
    <>
      <label className="field">
        检索器
        <select value={value.engine} onChange={(e) => set({ engine: e.target.value as FwRetriever['engine'] })}>
          <option value="backend">Go 后端检索（知识库）</option>
          <option value="local">LlamaIndex 本地索引</option>
        </select>
      </label>
      {value.engine === 'backend' ? (
        <>
          <label className="field">
            检索方式
            <select value={value.mode ?? 'hybrid'} onChange={(e) => set({ mode: e.target.value })}>
              {Object.entries(MODE_NAME).map(([k, v]) => <option key={k} value={k}>{v}</option>)}
            </select>
          </label>
          <label className="field">
            重排
            <select value={value.rerank ?? 'none'} onChange={(e) => set({ rerank: e.target.value })}>
              {Object.entries(RERANK_NAME).map(([k, v]) => <option key={k} value={k}>{v}</option>)}
            </select>
          </label>
          {advanced && (
            <>
              <label className="field">
                查询改写
                <select value={value.rewrite ?? ''} onChange={(e) => set({ rewrite: e.target.value })}>
                  <option value="">沿用知识库默认</option>
                  {Object.entries(REWRITE_NAME).map(([k, v]) => <option key={k} value={k}>{v}</option>)}
                </select>
              </label>
              <label className="field">
                上下文扩展
                <select value={value.contextWindow ?? 0} onChange={(e) => set({ contextWindow: Number(e.target.value) })}>
                  {[0, 1, 2].map((w) => <option key={w} value={w}>{WINDOW_NAME[w]}</option>)}
                </select>
              </label>
            </>
          )}
        </>
      ) : (
        <>
          <LocalFields value={value} onChange={onChange} />
          {advanced && (
            <label className="field">
              本地检索模式
              <select value={value.mode ?? 'hybrid'} onChange={(e) => set({ mode: e.target.value })}>
                {Object.entries(MODE_NAME).map(([k, v]) => <option key={k} value={k}>{v}</option>)}
              </select>
            </label>
          )}
        </>
      )}
    </>
  )
}

function LocalFields({ value, onChange }: { value: FwRetriever; onChange: (r: FwRetriever) => void }) {
  const set = (p: Partial<FwRetriever>) => onChange({ ...value, ...p })
  return (
    <>
      <label className="field">
        切分器
        <select value={value.splitter ?? 'sentence'} onChange={(e) => set({ splitter: e.target.value })}>
          {Object.entries(SPLITTER_NAME).map(([k, v]) => <option key={k} value={k}>{v}</option>)}
        </select>
      </label>
      <label className="field">
        块大小（字）
        <input type="number" min={50} max={4000} value={value.chunkSize ?? 360} onChange={(e) => set({ chunkSize: Number(e.target.value) })} style={{ width: 90 }} />
      </label>
      <label className="field">
        重叠（字）
        <input type="number" min={0} max={1999} value={value.chunkOverlap ?? 60} onChange={(e) => set({ chunkOverlap: Number(e.target.value) })} style={{ width: 80 }} />
      </label>
    </>
  )
}

function QueryTab() {
  const [cfg, setCfg] = useState<FwRetriever>({ engine: 'backend', mode: 'hybrid', rerank: 'none', rewrite: '', contextWindow: 0 })
  const [question, setQuestion] = useState('')
  const [res, setRes] = useState<{ answer: string; citations: FwCitation[]; retriever: string; durationMs?: number } | null>(null)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const abortRef = useRef<AbortController | null>(null)

  const ask = async () => {
    if (!question.trim() || busy) return
    const ctl = new AbortController()
    abortRef.current = ctl
    setBusy(true)
    setErr('')
    setRes({ answer: '', citations: [], retriever: '' })
    try {
      await stream(
        '/api/frameworks/query_stream',
        { question, topK: 4, ...cfg },
        (e) => {
          setRes((prev) => {
            const cur = prev ?? { answer: '', citations: [], retriever: '' }
            if (e.type === 'start') return { ...cur, retriever: e.data?.retriever ?? cur.retriever }
            if (e.type === 'citations') return { ...cur, citations: (e.data as FwCitation[]) ?? cur.citations }
            if (e.type === 'delta') return { ...cur, answer: cur.answer + String(e.data ?? '') }
            if (e.type === 'done')
              return {
                answer: e.data?.answer ?? cur.answer,
                citations: e.data?.citations ?? cur.citations,
                retriever: e.data?.retriever ?? cur.retriever,
                durationMs: e.data?.durationMs,
              }
            if (e.type === 'error') setErr(String(e.data ?? '检索失败'))
            return cur
          })
        },
        ctl.signal,
      )
    } catch (e) {
      if (!ctl.signal.aborted) setErr(errText(e))
    } finally {
      abortRef.current = null
      setBusy(false)
    }
  }

  return (
    <>
      <section className="card">
        <h3>LlamaIndex 检索问答</h3>
        <p className="muted small">
          用 LlamaIndex 的流式 RetrieverQueryEngine 回答：支持接 Go 后端混合检索（含查询改写与上下文扩展），也可切换为 LlamaIndex 本地混合/向量索引对比。
        </p>
        <div className="inline-form">
          <RetrieverFields value={cfg} onChange={setCfg} advanced />
        </div>
        <div className="inline-form">
          <label className="field grow">
            问题
            <input value={question} maxLength={4000} placeholder="例如：VPN 连不上怎么办？" onChange={(e) => setQuestion(e.target.value)} onKeyDown={(e) => e.key === 'Enter' && question.trim() && !busy && ask()} />
          </label>
          {busy ? (
            <button className="stop" onClick={() => abortRef.current?.abort()}>停止</button>
          ) : (
            <button className="primary" onClick={ask} disabled={!question.trim()}>提问</button>
          )}
        </div>
        {err && <p className="error">{err}</p>}
      </section>
      {res && (
        <section className="card">
          <div className="row between">
            <h3 style={{ margin: 0 }}>回答</h3>
            <span className="muted small">
              {res.retriever}
              {res.durationMs !== undefined && <> · {res.durationMs} ms</>}
            </span>
          </div>
          {res.answer ? <Markdown className="bubble spaced" text={res.answer} /> : busy ? <div className="bubble spaced muted">检索与生成中…</div> : null}
          <h4>检索到的资料</h4>
          <Citations items={res.citations} />
        </section>
      )}
    </>
  )
}

const DEFAULT_CONFIGS: FwRetriever[] = [
  { engine: 'backend', mode: 'hybrid', rerank: 'none' },
  { engine: 'backend', mode: 'vector', rerank: 'none' },
  { engine: 'local', splitter: 'sentence', chunkSize: 360, chunkOverlap: 60 },
  { engine: 'local', splitter: 'markdown', chunkSize: 360, chunkOverlap: 60 },
]

function EvalTab({ canRun }: { canRun: boolean }) {
  const [configs, setConfigs] = useState<FwRetriever[]>(DEFAULT_CONFIGS)
  const [k, setK] = useState(3)
  const [report, setReport] = useState<FwEvalReport | null>(null)
  const [selected, setSelected] = useState(0)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')

  const run = async () => {
    setBusy(true)
    setErr('')
    try {
      const r = await api.post<FwEvalReport>('/api/frameworks/eval', { set: 'retrieval', k, configs })
      setReport(r)
      setSelected(Math.max(0, r.results.findIndex((x) => x.label === r.best)))
    } catch (e) {
      setErr(errText(e))
    } finally {
      setBusy(false)
    }
  }
  const rows = (report?.results ?? []).map((r) => ({ ...r, mode: '', rerank: '', evidenceRecall: r.evidenceRecall ?? 0 }) as RetrievalResult)

  return (
    <>
      <section className="card">
        <h3>检索器对比</h3>
        <p className="muted small">
          用评测集 retrieval 里的问题，同时评测 Go 后端检索和 LlamaIndex 本地索引：看期望文档能否进前 {k} 条（Recall@{k}）、是否排第一（Hit@1）、平均倒数排名（MRR），以及期望原文有没有被召回。
        </p>
        {configs.map((c, i) => (
          <div key={i} className="inline-form">
            <RetrieverFields value={c} onChange={(v) => setConfigs(configs.map((x, j) => (j === i ? v : x)))} />
            <button onClick={() => setConfigs(configs.filter((_, j) => j !== i))} disabled={configs.length <= 1}>移除</button>
          </div>
        ))}
        <div className="inline-form">
          <button onClick={() => setConfigs([...configs, { engine: 'local', splitter: 'sentence', chunkSize: 500, chunkOverlap: 80 }])} disabled={configs.length >= 8}>添加检索器</button>
          <label className="field">
            K
            <select value={k} onChange={(e) => setK(Number(e.target.value))}>
              {[1, 3, 5, 10].map((n) => <option key={n} value={n}>{n}</option>)}
            </select>
          </label>
          <button className="primary" onClick={run} disabled={busy || !canRun || configs.length === 0}>{busy ? '评测中…' : '开始对比'}</button>
          {!canRun && <span className="muted small">只读成员不能发起评测</span>}
        </div>
        {err && <p className="error">{err}</p>}
      </section>
      {report && rows.length > 0 && (
        <section className="card">
          <div className="row between">
            <h3 style={{ margin: 0 }}>对比结果</h3>
            <span className="muted small">评测集 {report.set} · {rows[0].cases} 题 · 本地索引向量模型 {report.embedding}</span>
          </div>
          <RetrievalTable rows={rows} selected={selected} onSelect={setSelected} />
          <p className="muted small">点一行看逐题结果。★ 是 MRR 最高的检索器。</p>
          {rows[selected] && <MissTable r={rows[selected]} />}
        </section>
      )}
    </>
  )
}

function IndexTab({ canReindex }: { canReindex: boolean }) {
  const [cfg, setCfg] = useState<FwRetriever>({ engine: 'local', splitter: 'sentence', chunkSize: 360, chunkOverlap: 60 })
  const [data, setData] = useState<FwDocuments | null>(null)
  const [built, setBuilt] = useState<FwIndexMeta | null>(null)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')

  const query = () => new URLSearchParams({ splitter: cfg.splitter ?? 'sentence', chunkSize: String(cfg.chunkSize ?? 360), chunkOverlap: String(cfg.chunkOverlap ?? 60) })
  const load = async () => {
    setBusy(true)
    setErr('')
    try {
      setData(await api.get<FwDocuments>(`/api/frameworks/documents?${query()}`))
    } catch (e) {
      setErr(errText(e))
    } finally {
      setBusy(false)
    }
  }
  const reindex = async () => {
    setBusy(true)
    setErr('')
    try {
      setBuilt(await api.post<FwIndexMeta>('/api/frameworks/reindex', cfg))
      setData(await api.get<FwDocuments>(`/api/frameworks/documents?${query()}`))
    } catch (e) {
      setErr(errText(e))
    } finally {
      setBusy(false)
    }
  }

  const meta = built ?? data?.index
  return (
    <>
      <section className="card">
        <h3>LlamaIndex 本地索引</h3>
        <p className="muted small">
          本地索引直接读取服务器上的知识库目录，用 LlamaIndex 切分并向量化后存到磁盘，并自动建立内存 BM25 索引以支持本地混合检索。
        </p>
        <div className="inline-form">
          <LocalFields value={cfg} onChange={setCfg} />
          <button onClick={load} disabled={busy}>{busy ? '加载中…' : '查看文档'}</button>
          {canReindex && <button className="primary" onClick={reindex} disabled={busy}>重建索引</button>}
        </div>
        {err && <p className="error">{err}</p>}
        {meta && (
          <p className="small">
            {meta.label}：{meta.documents} 篇文档，{meta.nodes} 个节点，向量模型 {meta.embedding}，
            {meta.loadedFrom === 'built' ? `刚刚构建（${meta.builtMs} ms）` : `构建于 ${meta.builtAt}`}
          </p>
        )}
      </section>
      {data && (
        <section className="card">
          <h3>文档（{data.documents.length}）</h3>
          <div className="table-wrap">
            <table>
              <thead><tr><th>文件</th><th>标题</th><th>节点数</th></tr></thead>
              <tbody>
                {data.documents.map((d) => (
                  <tr key={d.source}><td className="small">{d.source}</td><td>{d.title}</td><td className="nowrap">{d.nodes}</td></tr>
                ))}
              </tbody>
            </table>
          </div>
          {data.documents.length > 0 && (
            <p className="muted small">平均每篇 {(data.documents.reduce((a, d) => a + d.nodes, 0) / data.documents.length).toFixed(1)} 个节点。</p>
          )}
        </section>
      )}
    </>
  )
}
