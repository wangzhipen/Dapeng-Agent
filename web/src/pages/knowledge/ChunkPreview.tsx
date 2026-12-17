import { useEffect, useState } from 'react'
import { api, chunkLabel, type ChunkOptions, type ChunkPreview, type Doc, type KBConfigView } from '../../api'
import { ChunkFields, STRATEGY_HINT, errText } from './shared'

const SAMPLE = `# 差旅报销

## 住宿标准
一线城市每晚不超过 500 元，省会城市不超过 400 元。超标部分自理，特殊情况需部门负责人事先审批。

## 伙食补贴
出差期间伙食补贴每天 100 元，按自然日计算，不需要发票。`

// ChunkPreviewPanel 用两套切分配置切同一段文本，左右对照，不改动知识库。
export default function ChunkPreviewPanel({ cfg, docs }: { cfg: KBConfigView | null; docs: Doc[] }) {
  const strategies = cfg?.strategies ?? ['heading', 'sentence', 'fixed']
  const [docId, setDocId] = useState('')
  const [text, setText] = useState(SAMPLE)
  const [a, setA] = useState<ChunkOptions>({ strategy: 'heading', maxRunes: 360, overlap: 60 })
  const [b, setB] = useState<ChunkOptions>({ strategy: 'fixed', maxRunes: 200, overlap: 40 })
  const [res, setRes] = useState<(ChunkPreview | string)[]>([])
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    if (cfg) setA(cfg.chunk)
  }, [cfg])

  const run = async () => {
    setBusy(true)
    const body = (c: ChunkOptions) => (docId ? { docId, chunk: c } : { text, chunk: c })
    const out = await Promise.all(
      [a, b].map((c) => api.post<ChunkPreview>('/api/kb/chunk-preview', body(c)).catch((e) => errText(e))),
    )
    setRes(out)
    setBusy(false)
  }

  return (
    <section className="card">
      <h3>切分预览</h3>
      <p className="muted small">同一段文本用两套切分配置各切一次，对比块数、长度和每块内容。只是预览，不会改动知识库；确定后到“检索配置”里保存。</p>
      <div className="inline-form">
        <label className="field">
          文本来源
          <select value={docId} onChange={(e) => setDocId(e.target.value)}>
            <option value="">粘贴文本</option>
            {docs.map((d) => <option key={d.id} value={d.id}>{d.title}</option>)}
          </select>
        </label>
      </div>
      {!docId && <textarea className="mono" rows={7} value={text} onChange={(e) => setText(e.target.value)} />}
      <div className="grid2" style={{ marginTop: 8 }}>
        {[
          { c: a, set: setA, name: '配置 A' },
          { c: b, set: setB, name: '配置 B' },
        ].map(({ c, set, name }, i) => (
          <div key={name}>
            <h4>{name}</h4>
            <div className="inline-form">
              <ChunkFields value={c} onChange={set} strategies={strategies} />
            </div>
            <p className="muted small">{STRATEGY_HINT[c.strategy]}</p>
            {res[i] !== undefined && <PreviewResult r={res[i]} />}
          </div>
        ))}
      </div>
      <div className="row end">
        <button className="primary" onClick={run} disabled={busy}>{busy ? '切分中…' : '预览切分'}</button>
      </div>
    </section>
  )
}

function PreviewResult({ r }: { r: ChunkPreview | string }) {
  if (typeof r === 'string') return <p className="error">{r}</p>
  return (
    <>
      <p className="small">
        <b>{chunkLabel(r.chunk)}</b>：原文 {r.sourceRunes} 字，切成 <b>{r.count}</b> 块，平均 {r.avgRunes} 字（最短 {r.minRunes}，最长 {r.maxRunes}）
      </p>
      <div className="pieces">
        {r.pieces.map((p, i) => (
          <div className="piece" key={i}>
            <div className="piece-head">
              <span>#{i + 1} {p.heading}</span>
              <span>{p.runes} 字</span>
            </div>
            <div className="piece-text">{p.text}</div>
          </div>
        ))}
      </div>
    </>
  )
}
