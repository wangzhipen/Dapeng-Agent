import { useState } from 'react'
import { api, type ChunkOptions, type ChunkingResult, type EvalSet, type EvalSummary, type KBConfigView, type RetrievalResult } from '../../api'
import { ChunkFields, MODE_NAME, RERANK_NAME, errText } from '../knowledge/shared'
import { CaseTable, MissTable, PromptChanges, PromptTable, RetrievalTable } from './results'

function SetPicker({ sets, value, onChange, retrieval }: { sets: EvalSet[]; value: string; onChange: (s: string) => void; retrieval?: boolean }) {
  return (
    <label className="field">
      评测集
      <select value={value} onChange={(e) => onChange(e.target.value)}>
        {sets.filter((s) => (retrieval ? s.retrievalCases > 0 : s.cases > 0)).map((s) => (
          <option key={s.name} value={s.name}>{s.name}（{retrieval ? s.retrievalCases : s.cases} 条）</option>
        ))}
      </select>
    </label>
  )
}

function Note({ value, onChange }: { value: string; onChange: (s: string) => void }) {
  return (
    <label className="field grow">
      这次改了什么（会记进实验记录）
      <input value={value} maxLength={200} placeholder="例如：v3 要求先查知识库再回答" onChange={(e) => onChange(e.target.value)} />
    </label>
  )
}

const saved = (id?: string) => (id ? <span className="muted small">已保存为实验记录 {id}</span> : null)

export function PromptRun({ sets, versions, canRun }: { sets: EvalSet[]; versions: string[]; canRun: boolean }) {
  const [set, setSet] = useState('default')
  const [picked, setPicked] = useState<string[]>(versions)
  const [note, setNote] = useState('')
  const [judge, setJudge] = useState(false)
  const [sums, setSums] = useState<EvalSummary[] | null>(null)
  const [id, setId] = useState('')
  const [detail, setDetail] = useState(0)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')

  const ordered = versions.filter((v) => picked.includes(v))
  const run = async () => {
    setBusy(true)
    setErr('')
    try {
      const r = await api.post<{ id: string; summaries: EvalSummary[] }>('/api/eval/run', { set, versions: ordered, note, judge })
      setSums(r.summaries)
      setId(r.id)
      setDetail(r.summaries.length - 1)
    } catch (e) {
      setErr(errText(e))
    } finally {
      setBusy(false)
    }
  }

  return (
    <>
      <section className="card">
        <h3>提示词版本对比</h3>
        <p className="muted small">同一组问题分别用几个提示词版本回答，按工具选择、检索召回、关键词、引用、拒答打分；勾选「模型评审忠实度」后，再让模型检查回答有没有编造资料里没有的内容。写操作在评测时只演练不执行。</p>
        <div className="inline-form">
          <SetPicker sets={sets} value={set} onChange={setSet} />
          <div className="field">
            版本
            <div className="row">
              {versions.map((v) => (
                <label key={v} className="check">
                  <input type="checkbox" checked={picked.includes(v)} onChange={(e) => setPicked(e.target.checked ? [...picked, v] : picked.filter((x) => x !== v))} />
                  {v}
                </label>
              ))}
            </div>
          </div>
          <Note value={note} onChange={setNote} />
          <label className="check" title="让对话模型检查回答里的数字、条件是否都能在检索片段和查询结果里找到依据；每条用例多一次模型调用，评测会慢一些">
            <input type="checkbox" checked={judge} onChange={(e) => setJudge(e.target.checked)} />
            模型评审忠实度
          </label>
          <button className="primary" onClick={run} disabled={busy || ordered.length === 0 || ordered.length > 4 || !canRun}>{busy ? '评测中…' : '开始评测'}</button>
        </div>
        {ordered.length > 4 && <p className="error small">一次最多对比 4 个版本</p>}
        {err && <p className="error">{err}</p>}
        {sums && (
          <>
            <PromptTable sums={sums} />
            {saved(id)}
            <PromptChanges key={id} sums={sums} />
          </>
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
          <CaseTable results={sums[detail].results} />
        </section>
      )}
    </>
  )
}

const MODES = ['vector', 'keyword', 'hybrid']

export function RetrievalRun({ sets, cfg, canRun }: { sets: EvalSet[]; cfg: KBConfigView | null; canRun: boolean }) {
  const reranks = (cfg?.rerankModes ?? ['none', 'local', 'llm']).filter((m) => m !== 'api' || cfg?.apiRerank)
  const [set, setSet] = useState('retrieval')
  const [k, setK] = useState(3)
  const [picked, setPicked] = useState<string[]>(['vector/none', 'keyword/none', 'hybrid/none', 'hybrid/local'])
  const [note, setNote] = useState('')
  const [rows, setRows] = useState<RetrievalResult[] | null>(null)
  const [id, setId] = useState('')
  const [sel, setSel] = useState(0)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')

  const toggle = (key: string) => setPicked(picked.includes(key) ? picked.filter((x) => x !== key) : [...picked, key])
  const run = async () => {
    setBusy(true)
    setErr('')
    try {
      const configs = picked.map((p) => ({ mode: p.split('/')[0], rerank: p.split('/')[1] }))
      const r = await api.post<{ id: string; results: RetrievalResult[] }>('/api/eval/retrieval', { set, k, configs, note })
      setRows(r.results)
      setId(r.id)
      const best = r.results.reduce((b, x, i) => (x.mrr > r.results[b].mrr ? i : b), 0)
      setSel(best)
    } catch (e) {
      setErr(errText(e))
    } finally {
      setBusy(false)
    }
  }

  return (
    <section className="card">
      <h3>检索方式对比</h3>
      <p className="muted small">
        只测检索，不调用对话模型（大模型打分重排除外）。Recall@K：期望文档出现在前 K 条的比例；Hit@1：第一条就是期望文档的比例；MRR：期望文档名次倒数的平均；原文召回：前 K 条片段里包含期望原文的比例。
      </p>
      <div className="inline-form">
        <SetPicker sets={sets} value={set} onChange={setSet} retrieval />
        <label className="field">
          K
          <input type="number" min={1} max={20} value={k} onChange={(e) => setK(Number(e.target.value))} />
        </label>
        <Note value={note} onChange={setNote} />
      </div>
      <div className="table-wrap">
        <table className="compare">
          <thead><tr><th>召回 \ 重排</th>{reranks.map((r) => <th key={r}>{RERANK_NAME[r] ?? r}</th>)}</tr></thead>
          <tbody>
            {MODES.map((m) => (
              <tr key={m}>
                <td className="nowrap">{MODE_NAME[m]}</td>
                {reranks.map((r) => (
                  <td key={r}><input type="checkbox" checked={picked.includes(`${m}/${r}`)} onChange={() => toggle(`${m}/${r}`)} /></td>
                ))}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <div className="row end">
        {picked.length > 8 && <span className="error small">一次最多 8 种组合</span>}
        <button className="primary" onClick={run} disabled={busy || !canRun || picked.length === 0 || picked.length > 8}>{busy ? '评测中…' : '开始评测'}</button>
      </div>
      {err && <p className="error">{err}</p>}
      {rows && (
        <>
          <RetrievalTable rows={rows} selected={sel} onSelect={setSel} />
          {saved(id)}
          {rows[sel] && <MissTable key={rows[sel].label} r={rows[sel]} />}
        </>
      )}
    </section>
  )
}

const DEFAULT_CHUNKS: ChunkOptions[] = [
  { strategy: 'heading', maxRunes: 360, overlap: 60 },
  { strategy: 'sentence', maxRunes: 360, overlap: 60 },
  { strategy: 'fixed', maxRunes: 360, overlap: 60 },
  { strategy: 'heading', maxRunes: 160, overlap: 30 },
]

export function ChunkingRun({ sets, cfg, canRun }: { sets: EvalSet[]; cfg: KBConfigView | null; canRun: boolean }) {
  const reranks = (cfg?.rerankModes ?? ['none', 'local', 'llm']).filter((m) => m !== 'api' || cfg?.apiRerank)
  const [set, setSet] = useState('retrieval')
  const [k, setK] = useState(3)
  const [mode, setMode] = useState('hybrid')
  const [rerank, setRerank] = useState('none')
  const [chunks, setChunks] = useState<ChunkOptions[]>(DEFAULT_CHUNKS)
  const [note, setNote] = useState('')
  const [rows, setRows] = useState<ChunkingResult[] | null>(null)
  const [id, setId] = useState('')
  const [sel, setSel] = useState(0)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')

  const run = async () => {
    setBusy(true)
    setErr('')
    try {
      const r = await api.post<{ id: string; results: ChunkingResult[] }>('/api/eval/chunking', { set, k, mode, rerank, chunks, note })
      setRows(r.results)
      setId(r.id)
      setSel(r.results.reduce((b, x, i) => (x.mrr > r.results[b].mrr ? i : b), 0))
    } catch (e) {
      setErr(errText(e))
    } finally {
      setBusy(false)
    }
  }

  return (
    <section className="card">
      <h3>切分策略对比</h3>
      <p className="muted small">用知识库里已保存的原文，按每套切分配置在内存里各建一份临时索引，跑同一组检索题。正式知识库不受影响；选好后到 知识库 → 检索配置 保存并重建。</p>
      <div className="inline-form">
        <SetPicker sets={sets} value={set} onChange={setSet} retrieval />
        <label className="field">
          K
          <input type="number" min={1} max={20} value={k} onChange={(e) => setK(Number(e.target.value))} />
        </label>
        <label className="field">
          召回方式
          <select value={mode} onChange={(e) => setMode(e.target.value)}>
            {MODES.map((m) => <option key={m} value={m}>{MODE_NAME[m]}</option>)}
          </select>
        </label>
        <label className="field">
          重排
          <select value={rerank} onChange={(e) => setRerank(e.target.value)}>
            {reranks.map((r) => <option key={r} value={r}>{RERANK_NAME[r] ?? r}</option>)}
          </select>
        </label>
        <Note value={note} onChange={setNote} />
      </div>
      <h4>切分配置（最多 6 套）</h4>
      {chunks.map((c, i) => (
        <div className="inline-form" key={i} style={{ marginBottom: 6 }}>
          <ChunkFields value={c} strategies={cfg?.strategies ?? ['heading', 'sentence', 'fixed']} onChange={(v) => setChunks(chunks.map((x, j) => (j === i ? v : x)))} />
          <button className="link danger" disabled={chunks.length <= 1} onClick={() => setChunks(chunks.filter((_, j) => j !== i))}>移除</button>
        </div>
      ))}
      <div className="row between">
        <button disabled={chunks.length >= 6} onClick={() => setChunks([...chunks, cfg?.chunk ?? DEFAULT_CHUNKS[0]])}>加一套</button>
        <button className="primary" onClick={run} disabled={busy || !canRun}>{busy ? '评测中…' : '开始对比'}</button>
      </div>
      {err && <p className="error">{err}</p>}
      {rows && (
        <>
          <RetrievalTable rows={rows} chunking selected={sel} onSelect={setSel} />
          {saved(id)}
          {rows[sel] && <MissTable key={rows[sel].label} r={rows[sel]} />}
        </>
      )}
    </section>
  )
}
