import { useEffect, useState } from 'react'
import { api, atLeast, fmtTime, type Job, type WorkflowDef, type WorkflowRun } from '../api'
import { useSession } from '../session'
import Markdown from '../Markdown'
import { Icon } from '../ui'

const STATUS: Record<string, string> = {
  running: '运行中',
  waiting_approval: '等待审批',
  succeeded: '成功',
  failed: '失败',
  rejected: '已驳回',
  skipped: '跳过',
}
const TYPE: Record<string, string> = { tool: '工具', retrieve: '检索', llm: '大模型', agent: '智能体', condition: '条件', approval: '审批' }

function show(v: unknown): string {
  if (v === undefined || v === null) return ''
  return typeof v === 'string' ? v : JSON.stringify(v, null, 2)
}

export default function WorkflowsPage() {
  const canRun = atLeast(useSession().role, 'member')
  const [defs, setDefs] = useState<WorkflowDef[]>([])
  const [runs, setRuns] = useState<WorkflowRun[]>([])
  const [jobs, setJobs] = useState<Job[]>([])
  const [sel, setSel] = useState('')
  const [inputs, setInputs] = useState<Record<string, string>>({})
  const [run, setRun] = useState<WorkflowRun | null>(null)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')

  const loadRuns = () => api.get<WorkflowRun[]>('/api/workflow-runs').then(setRuns)
  useEffect(() => {
    api.get<WorkflowDef[]>('/api/workflows').then((d) => {
      setDefs(d)
      if (d.length) setSel(d[0].id)
    })
    api.get<Job[]>('/api/automation/jobs').then(setJobs)
    loadRuns()
  }, [])

  const def = defs.find((d) => d.id === sel)
  useEffect(() => {
    const init: Record<string, string> = {}
    const samples: Record<string, string> = { ticket_id: 'T-1001', order_id: 'SO-20261208' }
    def?.inputs?.forEach((i) => (init[i.name] = i.default ?? samples[i.name] ?? ''))
    setInputs(init)
  }, [def])

  // 运行中时轮询
  useEffect(() => {
    if (!run || run.status !== 'running') return
    const t = setTimeout(() => api.get<WorkflowRun>(`/api/workflow-runs/${run.id}`).then(setRun), 800)
    return () => clearTimeout(t)
  }, [run])

  const start = async () => {
    setBusy(true)
    setErr('')
    try {
      setRun(await api.post<WorkflowRun>(`/api/workflows/${sel}/run`, { inputs }))
      loadRuns()
    } catch (e) {
      setErr((e as Error).message)
    } finally {
      setBusy(false)
    }
  }

  const approve = async (ok: boolean) => {
    if (!run) return
    setBusy(true)
    try {
      setRun(await api.post<WorkflowRun>(`/api/workflow-runs/${run.id}/approve`, { approve: ok, note: ok ? '同意' : '驳回' }))
      loadRuns()
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="page">
      <header className="page-head">
        <div className="page-title">
          <span className="page-icon"><Icon name="flow" size={18} /></span>
          <div>
            <h2>工作流编排</h2>
            <p className="muted">用 YAML 把工具调用、检索、大模型、条件分支和人工审批串成业务流程；可手动、定时或 Webhook 触发。</p>
          </div>
        </div>
      </header>
      <div className="split">
        <div className="list">
          {defs.map((d) => (
            <button key={d.id} className={`list-item ${d.id === sel ? 'active' : ''}`} onClick={() => { setSel(d.id); setRun(null) }}>
              <b>{d.name}</b>
              <small className="muted">{d.id}{d.schedule ? ` · 定时 ${d.schedule}` : ''}</small>
            </button>
          ))}
          <h4>定时任务</h4>
          {jobs.map((j) => (
            <div key={j.workflow} className="job">
              <code>{j.workflow}</code>
              <small className="muted">{j.schedule} · 下次 {fmtTime(j.nextRun)}</small>
              {j.lastError && <small className="error">{j.lastError}</small>}
            </div>
          ))}
          {jobs.length === 0 && <small className="muted">没有定时工作流</small>}
        </div>

        <div className="grow col">
          {def && (
            <section className="card">
              <h3>{def.name}</h3>
              <p className="muted">{def.description}</p>
              <div className="flow">
                {def.steps.map((s, i) => {
                  const r = run?.steps.find((x) => x.id === s.id)
                  return (
                    <span key={s.id} className="flow-node-wrap">
                      <span className={`flow-node ${r?.status ?? ''}`} title={s.tool ?? ''}>
                        <small>{TYPE[s.type] ?? s.type}</small>
                        {s.name || s.id}
                      </span>
                      {i < def.steps.length - 1 && <span className="arrow">→</span>}
                    </span>
                  )
                })}
              </div>
              <div className="row">
                {def.inputs?.map((i) => (
                  <label key={i.name} className="field">
                    <span>{i.description || i.name}</span>
                    <input value={inputs[i.name] ?? ''} onChange={(e) => setInputs({ ...inputs, [i.name]: e.target.value })} />
                  </label>
                ))}
                <button className="primary" onClick={start} disabled={busy || !canRun} title={canRun ? '' : '只读成员不能运行工作流'}>运行</button>
              </div>
              {err && <p className="error">{err}</p>}
            </section>
          )}

          {run && (
            <section className="card">
              <div className="row between">
                <h3>运行 {run.id}</h3>
                <span className={`status ${run.status}`}>{STATUS[run.status] ?? run.status}</span>
              </div>
              {run.status === 'waiting_approval' && (
                <div className="confirm-card">
                  <div className="confirm-title">待审批：{run.approval}</div>
                  <div className="row end">
                    <button onClick={() => approve(false)} disabled={busy || !canRun}>驳回</button>
                    <button className="primary" onClick={() => approve(true)} disabled={busy || !canRun}>同意并继续</button>
                  </div>
                </div>
              )}
              {run.steps.map((s) => (
                <details key={s.id + s.durationMs} className="step">
                  <summary>
                    <span className={`status ${s.status}`}>{STATUS[s.status] ?? s.status}</span> {s.name || s.id}
                    <small className="muted"> · {TYPE[s.type] ?? s.type} · {s.durationMs} ms</small>
                  </summary>
                  {s.input !== undefined && (<><h5>输入</h5><pre>{show(s.input).slice(0, 4000)}</pre></>)}
                  {s.output !== undefined && (<><h5>输出</h5><pre>{show(s.output).slice(0, 4000)}</pre></>)}
                  {s.error && <pre className="error">{s.error}</pre>}
                </details>
              ))}
              {run.output !== undefined && run.output !== null && (
                <>
                  <h4>最终输出</h4>
                  {typeof run.output === 'string' ? <Markdown className="output-md" text={run.output} /> : <pre className="output">{show(run.output)}</pre>}
                </>
              )}
              {run.error && <p className="error">{run.error}</p>}
            </section>
          )}

          <section className="card">
            <h3>最近运行</h3>
            <table>
              <thead><tr><th>时间</th><th>工作流</th><th>触发</th><th>状态</th><th></th></tr></thead>
              <tbody>
                {runs.map((r) => (
                  <tr key={r.id}>
                    <td><small>{fmtTime(r.createdAt)}</small></td>
                    <td>{r.workflow}</td>
                    <td>{r.trigger}</td>
                    <td><span className={`status ${r.status}`}>{STATUS[r.status] ?? r.status}</span></td>
                    <td><button className="link" onClick={() => { setSel(r.workflow); setRun(r) }}>查看</button></td>
                  </tr>
                ))}
              </tbody>
            </table>
          </section>
        </div>
      </div>
    </div>
  )
}
