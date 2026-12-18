import { useEffect, useState } from 'react'
import { api, atLeast, fmtTime, pct, type Metrics, type TraceRecord } from '../api'
import { useSession } from '../session'
import Markdown from '../Markdown'
import { Empty, ErrorState, Icon, Loading } from '../ui'

const WINDOWS = [
  ['24', '近 24 小时'],
  ['168', '近 7 天'],
  ['720', '近 30 天'],
  ['2160', '近 90 天'],
  ['8760', '近一年'],
] as const

const statusName: Record<string, string> = {
  done: '完成',
  succeeded: '成功',
  error: '出错',
  failed: '失败',
  rejected: '已拒绝',
  cancelled: '已停止',
  running: '进行中',
  waiting_confirm: '等确认',
  waiting_approval: '等审批',
  waiting: '等待中',
}

const kindName: Record<string, string> = { chat: '对话', workflow: '工作流', eval: '评测' }

export default function ObservePage() {
  const [m, setM] = useState<Metrics | null>(null)
  const [traces, setTraces] = useState<TraceRecord[] | null>(null)
  const [kind, setKind] = useState('chat')
  const [hours, setHours] = useState('168')
  const [status, setStatus] = useState('')
  const [feedback, setFeedback] = useState('')
  const [kw, setKw] = useState('')
  const [q, setQ] = useState('')
  const [sel, setSel] = useState<TraceRecord | null>(null)
  const [err, setErr] = useState('')
  const [tick, setTick] = useState(0)

  useEffect(() => {
    const t = setTimeout(() => setQ(kw.trim()), 350)
    return () => clearTimeout(t)
  }, [kw])

  useEffect(() => {
    let live = true
    setErr('')
    setTraces(null)
    const p = new URLSearchParams({ limit: '200', hours })
    if (kind) p.set('kind', kind)
    if (status) p.set('status', status)
    if (feedback) p.set('feedback', feedback)
    if (q) p.set('q', q)
    Promise.all([api.get<Metrics>(`/api/metrics?hours=${hours}`), api.get<TraceRecord[]>(`/api/traces?${p}`)])
      .then(([mm, tt]) => {
        if (!live) return
        setM(mm)
        setTraces(tt)
      })
      .catch((e) => live && setErr(e.message))
    return () => {
      live = false
    }
  }, [kind, hours, status, feedback, q, tick])

  const windowName = WINDOWS.find(([v]) => v === hours)?.[1] ?? ''
  const filtered = !!(status || feedback || q)

  return (
    <div className="page">
      <header className="page-head">
        <div className="page-title">
          <span className="page-icon"><Icon name="activity" size={18} /></span>
          <div>
            <h2>运行监控</h2>
            <p className="muted">每次对话、工作流和评测都会记录完整链路（模型调用、工具调用、检索、审批），用来排查问题和持续调优。</p>
          </div>
        </div>
        <div className="row">
          <select value={hours} onChange={(e) => setHours(e.target.value)} aria-label="时间范围">
            {WINDOWS.map(([v, n]) => (
              <option key={v} value={v}>{n}</option>
            ))}
          </select>
          <button onClick={() => setTick((n) => n + 1)}><Icon name="refresh" size={15} /> 刷新</button>
        </div>
      </header>

      {m && (
        <div className="stats">
          <div className="stat"><small>{windowName}运行</small><b>{m.runs}</b>{m.truncated && <small className="muted">太多了，只统计了最近 5 万次</small>}</div>
          <div className="stat"><small>成功率</small><b>{m.finished ? pct(m.successRate) : '-'}</b>{(!!m.pending || !!m.declined) && <small className="muted">{[m.pending ? `${m.pending} 次进行中或等确认` : '', m.declined ? `${m.declined} 次被用户拒绝或停止` : ''].filter(Boolean).join('，')}，不计入</small>}</div>
          <div className="stat"><small>平均延迟</small><b className="nowrap">{fmtMs(Math.round(m.avgLatencyMs))}</b><small className="muted">P95 {fmtMs(m.p95LatencyMs)}</small></div>
          <div className="stat"><small>平均 token</small><b>{Math.round(m.avgTokens)}</b></div>
          <div className="stat"><small>带引用的回答</small><b>{pct(m.withCitationRate)}</b></div>
          <div className="stat"><small>用户好评率</small><b>{m.feedbackCount ? pct(m.positiveRate) : '-'}</b><small className="muted">{m.feedbackCount} 条反馈</small></div>
        </div>
      )}

      <div className="grid2">
        <section className="card">
          <div className="row between">
            <h3>运行记录</h3>
            <div className="tabs">
              {(['chat', 'workflow', 'eval', ''] as const).map((k) => (
                <button key={k} className={kind === k ? 'active' : ''} onClick={() => setKind(k)}>{k ? kindName[k] : '全部'}</button>
              ))}
            </div>
          </div>
          <div className="row wrap audit-filters">
            <label className="search">
              <Icon name="search" size={15} />
              <input value={kw} onChange={(e) => setKw(e.target.value)} placeholder="搜问题、回答、错误或工具名" aria-label="搜索运行记录" />
            </label>
            <select value={status} onChange={(e) => setStatus(e.target.value)} aria-label="状态">
              <option value="">全部状态</option>
              <option value="done">完成</option>
              <option value="failed">出错</option>
              <option value="declined">用户拒绝或停止</option>
              <option value="waiting_confirm">等确认</option>
              <option value="waiting_approval">等审批</option>
            </select>
            <select value={feedback} onChange={(e) => setFeedback(e.target.value)} aria-label="用户反馈">
              <option value="">全部反馈</option>
              <option value="-1">只看差评</option>
              <option value="1">只看好评</option>
            </select>
          </div>
          {err ? (
            <ErrorState error={err} retry={() => setTick((n) => n + 1)} />
          ) : traces === null ? (
            <Loading />
          ) : traces.length === 0 ? (
            <Empty icon="activity" title={filtered ? '没有符合条件的记录' : `${windowName}还没有运行记录`} desc={filtered ? '换个关键词或放宽筛选条件试试。' : '去对话或运行一次工作流后，这里会出现完整链路。'} />
          ) : (
            <div className="table-wrap">
              <table>
                <thead><tr><th>时间</th><th>智能体</th><th>问题</th><th>状态</th><th>耗时</th><th>反馈</th></tr></thead>
                <tbody>
                  {traces.map((t) => (
                    <tr key={t.id} className={sel?.id === t.id ? 'selected' : ''} onClick={() => setSel(t)}>
                      <td><small>{fmtTime(t.startedAt)}</small></td>
                      <td>{t.agent}</td>
                      <td className="clip"><div title={t.error || t.question}>{t.question}</div></td>
                      <td><span className={`status ${t.status}`}>{statusName[t.status] ?? t.status}</span></td>
                      <td className="nowrap">{fmtMs(t.durationMs)}</td>
                      <td>{t.feedback === 1 ? '👍' : t.feedback === -1 ? '👎' : ''}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </section>

        <section className="card">
          {!sel && m && (
            <>
              <h3>工具调用统计</h3>
              <table>
                <thead><tr><th>工具</th><th>调用</th><th>失败</th><th>平均耗时</th></tr></thead>
                <tbody>
                  {m.tools.length === 0 && <tr><td colSpan={4} className="muted">这段时间没有工具调用</td></tr>}
                  {m.tools.map((t) => (
                    <tr key={t.name}><td><code>{t.name}</code></td><td>{t.calls}</td><td>{t.errors}</td><td>{fmtMs(Math.round(t.avgMs))}</td></tr>
                  ))}
                </tbody>
              </table>
              <p className="muted small">点一条运行记录查看完整链路：每次模型调用、工具调用、检索和审批的输入输出与耗时。</p>
            </>
          )}
          {sel && (
            <>
              <div className="row between">
                <h3>链路 {sel.id}</h3>
                <button className="link" onClick={() => setSel(null)}>返回统计</button>
              </div>
              <p className="muted small">{statusName[sel.status] ?? sel.status} · {sel.model} · 提示词 {sel.promptVersion || '-'} · {sel.tokens} tokens · {fmtMs(sel.durationMs)}</p>
              {sel.kind === 'chat' && <ToEval id={sel.id} bad={sel.feedback < 0} />}
              {sel.error && <div className="error-state" role="alert"><Icon name="alert" size={16} /><div className="grow">{sel.error}</div></div>}
              <p><b>问：</b>{sel.question}</p>
              {sel.steps.map((s, i) => (
                <details key={i} className="step">
                  <summary>
                    <span className="chip">{s.type}</span> {s.name} <small className="muted">· {fmtMs(s.durationMs)}{s.tokens ? ` · ${s.tokens} tokens` : ''}</small>
                    {s.error && <span className="error"> · 失败</span>}
                  </summary>
                  {s.input && (<><h5>输入</h5><pre>{s.input}</pre></>)}
                  {s.output && (<><h5>输出</h5><pre>{s.output}</pre></>)}
                  {s.error && <pre className="error">{s.error}</pre>}
                </details>
              ))}
              <p><b>答：</b></p>
              {sel.answer ? <Markdown className="output-md" text={sel.answer} /> : <pre className="output error">{sel.error}</pre>}
            </>
          )}
        </section>
      </div>
    </div>
  )
}

function fmtMs(ms: number) {
  return ms >= 1000 ? `${(ms / 1000).toFixed(1)} s` : `${ms} ms`
}

// ToEval 把这次对话加入「评测与调优 → 待补评测」（差评已自动加入），补上期望后进评测集。
function ToEval({ id, bad }: { id: string; bad: boolean }) {
  const role = useSession().role
  const [msg, setMsg] = useState('')
  useEffect(() => setMsg(''), [id])
  if (!atLeast(role, 'member')) return null
  const add = async () => {
    try {
      const r = await api.post<{ added: boolean }>('/api/eval/feedback', { traceId: id })
      setMsg(r.added ? '已加入「评测与调优 → 待补评测」' : '已经在待补评测清单里')
    } catch (e) {
      setMsg((e as Error).message)
    }
  }
  return (
    <p className="small">
      {msg ? <span className="muted">{msg}</span> : (
        <button className="link" onClick={add}>{bad ? '👎 差评已自动进入待补评测，点此确认' : '加入待补评测：补上期望结果后作为评测用例'}</button>
      )}
    </p>
  )
}
