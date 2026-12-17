import { useEffect, useState } from 'react'
import { api, atLeast, pct, type EvalCase, type EvalSummary, type PromptTemplate, type RetrievalResult } from '../api'
import { useSession } from '../session'

const CHECK: Record<string, string> = {
  tool: '工具选择',
  retrieval: '检索召回',
  keywords: '关键词',
  citation: '引用',
  refusal: '正确拒答',
  no_false_refusal: '不误拒',
}

export default function EvalPage() {
  const canRun = atLeast(useSession().role, 'member')
  const [cases, setCases] = useState<EvalCase[]>([])
  const [versions, setVersions] = useState<string[]>([])
  const [picked, setPicked] = useState<string[]>([])
  const [sums, setSums] = useState<EvalSummary[] | null>(null)
  const [ret, setRet] = useState<RetrievalResult[] | null>(null)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const [detail, setDetail] = useState(0)

  useEffect(() => {
    api.get<EvalCase[]>('/api/eval/cases').then(setCases)
    api.get<PromptTemplate[]>('/api/prompts').then((l) => {
      const a = l.find((t) => t.id === 'assistant')
      const vs = a?.versions.map((v) => v.version) ?? []
      setVersions(vs)
      setPicked(vs)
    })
  }, [])

  const run = async () => {
    setBusy(true)
    setErr('')
    try {
      const r = await api.post<{ summaries: EvalSummary[] }>('/api/eval/run', { versions: picked })
      setSums(r.summaries)
      setDetail(r.summaries.length - 1)
    } catch (e) {
      setErr((e as Error).message)
    } finally {
      setBusy(false)
    }
  }
  const runRetrieval = async () => setRet(await api.post<RetrievalResult[]>('/api/eval/retrieval', { k: 3 }))

  const metricKeys = sums ? Array.from(new Set(sums.flatMap((s) => Object.keys(s.metrics ?? {})))) : []

  return (
    <div className="page">
      <header className="page-head">
        <div>
          <h2>评测与调优</h2>
          <p className="muted">用评测集（evals/default.yaml，共 {cases.length} 条）给提示词版本和检索策略打分，用数据决定改动是否上线。写操作在评测时只演练不执行。</p>
        </div>
      </header>

      <section className="card">
        <h3>提示词版本对比</h3>
        <div className="row">
          {versions.map((v) => (
            <label key={v} className="check">
              <input type="checkbox" checked={picked.includes(v)} onChange={(e) => setPicked(e.target.checked ? [...picked, v] : picked.filter((x) => x !== v))} />
              {v}
            </label>
          ))}
          <button className="primary" onClick={run} disabled={busy || picked.length === 0 || !canRun}>{busy ? '评测中…' : '开始评测'}</button>
        </div>
        {err && <p className="error">{err}</p>}
        {sums && (
          <table className="compare">
            <thead>
              <tr><th>指标</th>{sums.map((s) => <th key={s.promptVersion}>{s.promptVersion}</th>)}</tr>
            </thead>
            <tbody>
              <tr><td>通过率</td>{sums.map((s) => <td key={s.promptVersion}><b>{pct(s.passRate)}</b></td>)}</tr>
              <tr><td>平均得分</td>{sums.map((s) => <td key={s.promptVersion}>{s.avgScore.toFixed(3)}</td>)}</tr>
              {metricKeys.map((k) => (
                <tr key={k}><td>{CHECK[k] ?? k}</td>{sums.map((s) => <td key={s.promptVersion}>{s.metrics[k] === undefined ? '-' : pct(s.metrics[k])}</td>)}</tr>
              ))}
              <tr><td>平均延迟</td>{sums.map((s) => <td key={s.promptVersion}>{Math.round(s.avgLatencyMs)} ms</td>)}</tr>
              <tr><td>平均 token</td>{sums.map((s) => <td key={s.promptVersion}>{Math.round(s.avgTokens)}</td>)}</tr>
            </tbody>
          </table>
        )}
      </section>

      {sums && sums[detail] && (
        <section className="card">
          <div className="row between">
            <h3>逐条结果</h3>
            <div className="tabs">
              {sums.map((s, i) => (
                <button key={s.promptVersion} className={i === detail ? 'active' : ''} onClick={() => setDetail(i)}>{s.promptVersion}</button>
              ))}
            </div>
          </div>
          <table>
            <thead><tr><th></th><th>用例</th><th>问题</th><th>检查项</th><th>回答</th></tr></thead>
            <tbody>
              {sums[detail].results.map((r) => (
                <tr key={r.id} className={r.pass ? '' : 'fail'}>
                  <td>{r.pass ? '✓' : '✗'}</td>
                  <td><code>{r.id}</code></td>
                  <td>{r.question}</td>
                  <td>
                    {Object.entries(r.checks).map(([k, v]) => (
                      <span key={k} className={`chip ${v >= 1 ? 'ok' : v > 0 ? 'mid' : 'bad'}`}>{CHECK[k] ?? k} {Math.round(v * 100)}</span>
                    ))}
                    {r.error && <div className="error small">{r.error}</div>}
                  </td>
                  <td className="clip">{r.answer}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </section>
      )}

      <section className="card">
        <div className="row between">
          <h3>检索策略对比</h3>
          <button onClick={runRetrieval} disabled={!canRun}>运行（Recall@3 / MRR）</button>
        </div>
        {ret && (
          <table>
            <thead><tr><th>策略</th><th>Recall@{ret[0]?.k}</th><th>MRR</th></tr></thead>
            <tbody>
              {ret.map((r) => (
                <tr key={r.mode}><td>{r.mode}</td><td>{pct(r.recallAtK)}</td><td>{r.mrr.toFixed(3)}</td></tr>
              ))}
            </tbody>
          </table>
        )}
      </section>
    </div>
  )
}
