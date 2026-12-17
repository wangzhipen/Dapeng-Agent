import { useEffect, useState } from 'react'
import {
  api,
  atLeast,
  type FrameworksStatus,
  type FwAgentRun,
  type FwCitation,
  type FwDocuments,
  type FwEvalReport,
  type FwIndexMeta,
  type FwQuery,
  type FwRetriever,
  type Profile,
  type RetrievalResult,
} from '../api'
import { useSession } from '../session'
import Markdown, { plainText } from '../Markdown'
import { MODE_NAME, RERANK_NAME, errText } from './knowledge/shared'
import { MissTable, RetrievalTable } from './eval/results'
import { Icon } from '../ui'

// LangChain / LlamaIndex 页面：调用独立的 Python 服务（agent-py），由 Go 后端转发并做鉴权。
// Python 服务只能调用只读工具，写操作仍然只在「智能体对话」里经人工确认后执行。

const TABS = [
  ['agent', 'LangChain 智能体'],
  ['query', 'LlamaIndex 问答'],
  ['eval', '检索器对比'],
  ['index', '本地索引'],
] as const
type Tab = (typeof TABS)[number][0]

const SPLITTER_NAME: Record<string, string> = { sentence: '按句切分（SentenceSplitter）', markdown: '按标题切分（MarkdownNodeParser）' }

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
              同一套知识库、提示词和只读工具，分别用 LangChain 智能体和 LlamaIndex 检索问答跑一遍，并和内置的 Go 检索做对比。
              会修改数据的工具不会交给框架服务，仍然只在「智能体对话」里经人工确认后执行。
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
          {tab === 'agent' && <AgentTab />}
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
    <table>
      <thead><tr><th>编号</th><th>来源</th><th>内容</th><th>分数</th></tr></thead>
      <tbody>
        {items.map((c) => (
          <tr key={c.n}>
            <td>[{c.n}]</td>
            <td className="small">{c.title || c.source}<div className="muted">{c.source}{c.heading ? ` · ${c.heading}` : ''}</div></td>
            <td className="clip small"><div>{plainText(c.text)}</div></td>
            <td className="small">{typeof c.score === 'number' ? c.score.toFixed(3) : '-'}</td>
          </tr>
        ))}
      </tbody>
    </table>
  )
}

function AgentTab() {
  const [agents, setAgents] = useState<Profile[]>([])
  const [agent, setAgent] = useState('')
  const [question, setQuestion] = useState('')
  const [run, setRun] = useState<FwAgentRun | null>(null)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')

  useEffect(() => {
    api.get<Profile[]>('/api/agents').then((a) => {
      setAgents(a)
      if (a.length) setAgent(a[0].id)
    })
  }, [])
  const profile = agents.find((a) => a.id === agent)

  const ask = async () => {
    setBusy(true)
    setErr('')
    try {
      setRun(await api.post<FwAgentRun>('/api/frameworks/agent', { question, agent }))
    } catch (e) {
      setErr(errText(e))
    } finally {
      setBusy(false)
    }
  }

  return (
    <>
      <section className="card">
        <h3>LangChain 智能体</h3>
        <p className="muted small">用 LangChain 的 create_agent（LangGraph）驱动：读取当前生效的提示词版本，把知识库检索和只读业务工具包装成 LangChain 工具，模型自己决定调用哪个。</p>
        <div className="inline-form">
          <label className="field">
            智能体
            <select value={agent} onChange={(e) => setAgent(e.target.value)}>
              {agents.map((a) => <option key={a.id} value={a.id}>{a.name}</option>)}
            </select>
          </label>
          <label className="field grow">
            问题
            <input value={question} maxLength={4000} placeholder="例如：出差住宿标准是多少？" onChange={(e) => setQuestion(e.target.value)} onKeyDown={(e) => e.key === 'Enter' && question.trim() && !busy && ask()} />
          </label>
          <button className="primary" onClick={ask} disabled={busy || !question.trim()}>{busy ? '思考中…' : '提问'}</button>
        </div>
        {profile && profile.examples.length > 0 && (
          <div className="row small" style={{ marginTop: 6 }}>
            <span className="muted">试试：</span>
            {profile.examples.slice(0, 4).map((x) => <button key={x} className="link" onClick={() => setQuestion(x)}>{x}</button>)}
          </div>
        )}
        {err && <p className="error">{err}</p>}
      </section>
      {run && (
        <section className="card">
          <div className="row between">
            <h3 style={{ margin: 0 }}>回答</h3>
            <span className="muted small">
              提示词 {run.prompt} {run.promptVersion} · {run.durationMs} ms
              {run.usage.inputTokens + run.usage.outputTokens > 0 && ` · ${run.usage.inputTokens + run.usage.outputTokens} tokens`}
            </span>
          </div>
          <Markdown className="bubble spaced" text={run.answer} />
          {run.skippedTools.length > 0 && (
            <p className="muted small">这些工具会修改数据，没有交给 LangChain：{run.skippedTools.join('、')}。需要时请到「智能体对话」里操作。</p>
          )}
          <h4>工具调用（{run.steps.length}）</h4>
          {run.steps.length === 0 ? (
            <p className="muted small">这次没有调用工具。</p>
          ) : (
            run.steps.map((s, i) => (
              <details key={i} className="step">
                <summary>
                  {i + 1}. {s.tool} {s.error ? <span className="chip bad">出错</span> : <span className="chip ok">完成</span>}
                  <span className="muted small"> {JSON.stringify(s.args)}</span>
                </summary>
                {s.error && <p className="error small">{s.error}</p>}
                {s.result && <pre>{s.result}</pre>}
              </details>
            ))
          )}
          <h4>引用</h4>
          <Citations items={run.citations} />
        </section>
      )}
    </>
  )
}

function RetrieverFields({ value, onChange }: { value: FwRetriever; onChange: (r: FwRetriever) => void }) {
  const set = (p: Partial<FwRetriever>) => onChange({ ...value, ...p })
  return (
    <>
      <label className="field">
        检索器
        <select value={value.engine} onChange={(e) => set({ engine: e.target.value as FwRetriever['engine'] })}>
          <option value="backend">Go 后端检索（知识库）</option>
          <option value="local">LlamaIndex 本地向量索引</option>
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
        </>
      ) : (
        <LocalFields value={value} onChange={onChange} />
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
  const [cfg, setCfg] = useState<FwRetriever>({ engine: 'backend', mode: 'hybrid', rerank: 'none' })
  const [question, setQuestion] = useState('')
  const [res, setRes] = useState<FwQuery | null>(null)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')

  const ask = async () => {
    setBusy(true)
    setErr('')
    try {
      setRes(await api.post<FwQuery>('/api/frameworks/query', { question, topK: 4, ...cfg }))
    } catch (e) {
      setErr(errText(e))
    } finally {
      setBusy(false)
    }
  }

  return (
    <>
      <section className="card">
        <h3>LlamaIndex 检索问答</h3>
        <p className="muted small">
          用 LlamaIndex 的 RetrieverQueryEngine 回答：检索器可以换成 Go 后端的混合检索，也可以换成 LlamaIndex 自己切分、向量化并持久化的本地索引，方便对比两种做法。第一次用某个本地切分配置时会先建索引，可能要等一会儿。
        </p>
        <div className="inline-form">
          <RetrieverFields value={cfg} onChange={setCfg} />
        </div>
        <div className="inline-form">
          <label className="field grow">
            问题
            <input value={question} maxLength={4000} placeholder="例如：VPN 连不上怎么办？" onChange={(e) => setQuestion(e.target.value)} onKeyDown={(e) => e.key === 'Enter' && question.trim() && !busy && ask()} />
          </label>
          <button className="primary" onClick={ask} disabled={busy || !question.trim()}>{busy ? '检索中…' : '提问'}</button>
        </div>
        {err && <p className="error">{err}</p>}
      </section>
      {res && (
        <section className="card">
          <div className="row between">
            <h3 style={{ margin: 0 }}>回答</h3>
            <span className="muted small">{res.retriever} · {res.durationMs} ms</span>
          </div>
          <Markdown className="bubble spaced" text={res.answer} />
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
          本地索引直接读取服务器上的知识库目录，用 LlamaIndex 切分并向量化后存到磁盘。每种切分配置单独一份；文档有变化时会自动重建，也可以由空间管理员手动重建。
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
          <table>
            <thead><tr><th>文件</th><th>标题</th><th>节点数</th></tr></thead>
            <tbody>
              {data.documents.map((d) => (
                <tr key={d.source}><td className="small">{d.source}</td><td>{d.title}</td><td>{d.nodes}</td></tr>
              ))}
            </tbody>
          </table>
          {data.documents.length > 0 && (
            <p className="muted small">平均每篇 {(data.documents.reduce((a, d) => a + d.nodes, 0) / data.documents.length).toFixed(1)} 个节点。</p>
          )}
        </section>
      )}
    </>
  )
}
