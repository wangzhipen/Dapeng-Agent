import { useEffect, useState } from 'react'
import { api, fmtTime, pct, type Metrics, type TraceRecord } from '../api'
import Markdown from '../Markdown'
import { Icon } from '../ui'

export default function ObservePage() {
  const [m, setM] = useState<Metrics | null>(null)
  const [traces, setTraces] = useState<TraceRecord[]>([])
  const [kind, setKind] = useState('chat')
  const [sel, setSel] = useState<TraceRecord | null>(null)

  const load = () => {
    api.get<Metrics>('/api/metrics').then(setM)
    api.get<TraceRecord[]>(`/api/traces?limit=100&kind=${kind}`).then(setTraces)
  }
  useEffect(load, [kind])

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
        <button onClick={load}>刷新</button>
      </header>

      {m && (
        <div className="stats">
          <div className="stat"><small>近 7 天对话</small><b>{m.runs}</b></div>
          <div className="stat"><small>成功率</small><b>{m.finished ? pct(m.successRate) : '-'}</b>{!!m.pending && <small className="muted">另有 {m.pending} 次进行中或等确认</small>}</div>
          <div className="stat"><small>平均 / P95 延迟</small><b>{Math.round(m.avgLatencyMs)} / {m.p95LatencyMs} ms</b></div>
          <div className="stat"><small>平均 token</small><b>{Math.round(m.avgTokens)}</b></div>
          <div className="stat"><small>带引用的回答</small><b>{pct(m.withCitationRate)}</b></div>
          <div className="stat"><small>用户好评率</small><b>{m.feedbackCount ? pct(m.positiveRate) : '-'}</b><small className="muted">{m.feedbackCount} 条反馈</small></div>
        </div>
      )}

      <div className="grid2">
        <section className="card">
          <div className="row between">
            <h3>运行记录</h3>
            <select value={kind} onChange={(e) => setKind(e.target.value)}>
              <option value="chat">对话</option>
              <option value="workflow">工作流</option>
              <option value="eval">评测</option>
              <option value="">全部</option>
            </select>
          </div>
          <table>
            <thead><tr><th>时间</th><th>智能体</th><th>问题</th><th>状态</th><th>耗时</th><th>反馈</th></tr></thead>
            <tbody>
              {traces.map((t) => (
                <tr key={t.id} className={sel?.id === t.id ? 'selected' : ''} onClick={() => setSel(t)}>
                  <td><small>{fmtTime(t.startedAt)}</small></td>
                  <td>{t.agent}</td>
                  <td className="clip"><div>{t.question}</div></td>
                  <td><span className={`status ${t.status}`}>{t.status}</span></td>
                  <td>{t.durationMs} ms</td>
                  <td>{t.feedback === 1 ? '👍' : t.feedback === -1 ? '👎' : ''}</td>
                </tr>
              ))}
              {traces.length === 0 && <tr><td colSpan={6} className="muted">暂无记录</td></tr>}
            </tbody>
          </table>
        </section>

        <section className="card">
          {!sel && m && (
            <>
              <h3>工具调用统计</h3>
              <table>
                <thead><tr><th>工具</th><th>调用</th><th>失败</th><th>平均耗时</th></tr></thead>
                <tbody>
                  {m.tools.map((t) => (
                    <tr key={t.name}><td><code>{t.name}</code></td><td>{t.calls}</td><td>{t.errors}</td><td>{Math.round(t.avgMs)} ms</td></tr>
                  ))}
                </tbody>
              </table>
              <p className="muted small">点击左侧一条记录查看完整链路。</p>
            </>
          )}
          {sel && (
            <>
              <div className="row between">
                <h3>链路 {sel.id}</h3>
                <button className="link" onClick={() => setSel(null)}>返回统计</button>
              </div>
              <p className="muted small">{sel.model} · 提示词 {sel.promptVersion} · {sel.tokens} tokens · {sel.durationMs} ms</p>
              <p><b>问：</b>{sel.question}</p>
              {sel.steps.map((s, i) => (
                <details key={i} className="step">
                  <summary>
                    <span className="chip">{s.type}</span> {s.name} <small className="muted">· {s.durationMs} ms{s.tokens ? ` · ${s.tokens} tokens` : ''}</small>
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
