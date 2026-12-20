import { useEffect, useState } from 'react'
import { api, type Hit, type KBConfigView, type SearchTrace } from '../../api'
import { Highlight, MODE_NAME, Rank, RERANK_NAME, REWRITE_NAME, ScoreBar, WINDOW_NAME, errText } from './shared'

// DebugPanel 跑一次检索并把每一步摊开：问题分词、两路召回、融合、重排、截断，以及每条候选为什么入选或落选。
export default function DebugPanel({ cfg }: { cfg: KBConfigView | null }) {
  const [query, setQuery] = useState('VPN 密码输错几次会锁定？')
  const [mode, setMode] = useState('hybrid')
  const [rerank, setRerank] = useState('none')
  const [topK, setTopK] = useState(4)
  const [candidates, setCandidates] = useState(20)
  const [minScore, setMinScore] = useState(0)
  const [rewrite, setRewrite] = useState('none')
  const [contextWindow, setContextWindow] = useState(0)
  const [trace, setTrace] = useState<SearchTrace | null>(null)
  const [hits, setHits] = useState<Hit[]>([])
  const [onlyFinal, setOnlyFinal] = useState(false)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')

  useEffect(() => {
    if (!cfg) return
    setMode(cfg.mode)
    setRerank(cfg.rerank)
    setTopK(cfg.topK)
    setCandidates(cfg.candidates)
    setMinScore(cfg.minScore)
    setRewrite(cfg.queryRewrite ?? 'none')
    setContextWindow(cfg.contextWindow ?? 0)
  }, [cfg])

  const run = async () => {
    if (!query.trim()) return
    setBusy(true)
    setErr('')
    try {
      const r = await api.post<{ hits: Hit[]; trace: SearchTrace }>('/api/kb/debug', {
        query,
        mode,
        rerank,
        topK,
        candidates,
        minScore,
        rewrite,
        contextWindow: contextWindow === 0 ? -1 : contextWindow,
      })
      setTrace(r.trace)
      setHits(r.hits ?? [])
    } catch (e) {
      setErr(errText(e))
    } finally {
      setBusy(false)
    }
  }

  const rows = trace ? trace.candidates.filter((c) => !onlyFinal || c.finalRank > 0) : []
  const maxRRF = Math.max(0, ...(trace?.candidates.map((c) => c.rrf) ?? []))
  const total = trace ? trace.stages.reduce((s, x) => s + x.ms, 0) : 0

  return (
    <section className="card">
      <h3>检索调试</h3>
      <p className="muted small">输入一个问题，看它在知识库里是怎么被找出来的：分词、向量召回、BM25 关键词召回、RRF 融合、重排、取前 K 条。每条候选都标出在各路的名次和落选原因。</p>
      <div className="row">
        <input className="grow" value={query} onChange={(e) => setQuery(e.target.value)} onKeyDown={(e) => e.key === 'Enter' && run()} placeholder="输入一个员工可能会问的问题" />
        <button className="primary" onClick={run} disabled={busy}>{busy ? '检索中…' : '检索'}</button>
      </div>
      <div className="inline-form" style={{ marginTop: 8 }}>
        <label className="field">
          召回方式
          <select value={mode} onChange={(e) => setMode(e.target.value)}>
            {Object.entries(MODE_NAME).map(([k, v]) => <option key={k} value={k}>{v}</option>)}
          </select>
        </label>
        <label className="field">
          重排
          <select value={rerank} onChange={(e) => setRerank(e.target.value)}>
            {(cfg?.rerankModes ?? ['none', 'local', 'llm', 'api']).map((m) => (
              <option key={m} value={m} disabled={m === 'api' && !cfg?.apiRerank}>{RERANK_NAME[m] ?? m}{m === 'api' && !cfg?.apiRerank ? '（未配置）' : ''}</option>
            ))}
          </select>
        </label>
        <label className="field">
          取前 K 条
          <input type="number" min={1} max={20} value={topK} onChange={(e) => setTopK(Number(e.target.value))} />
        </label>
        <label className="field">
          送去重排的候选数
          <input type="number" min={1} max={50} value={candidates} disabled={rerank === 'none'} onChange={(e) => setCandidates(Number(e.target.value))} />
        </label>
        <label className="field">
          最低相关度
          <input type="number" min={0} max={0.99} step={0.05} value={minScore} onChange={(e) => setMinScore(Number(e.target.value))} />
        </label>
        <label className="field">
          查询改写
          <select value={rewrite} onChange={(e) => setRewrite(e.target.value)}>
            {(cfg?.rewriteModes ?? ['none', 'rules', 'llm']).map((m) => (
              <option key={m} value={m}>{REWRITE_NAME[m] ?? m}</option>
            ))}
          </select>
        </label>
        <label className="field">
          上下文扩展
          <select value={contextWindow} onChange={(e) => setContextWindow(Number(e.target.value))}>
            {[0, 1, 2].map((w) => (
              <option key={w} value={w}>{WINDOW_NAME[w]}</option>
            ))}
          </select>
        </label>
      </div>
      {err && <p className="error">{err}</p>}

      {trace && (
        <>
          <h4>检索过程（共 {total.toFixed(1)} ms）</h4>
          <div className="stages">
            {trace.stages.map((s, i) => (
              <div key={s.name} style={{ display: 'contents' }}>
                {i > 0 && <span className="stage-arrow">→</span>}
                <div className="stage">
                  <b>{s.name}</b>
                  {s.count} 条 · {s.ms.toFixed(1)} ms
                </div>
              </div>
            ))}
          </div>
          <p className="small">
            <span className="muted">问题分词：</span>
            {trace.tokens.length === 0 ? <span className="muted">（没有可用于关键词匹配的词）</span> : trace.tokens.map((t) => <span key={t} className="chip">{t}</span>)}
            {trace.tokens.some((t) => /[\u4e00-\u9fff]{2}/.test(t)) && (
              <span className="muted" title="关键词召回（BM25）不依赖词典：中文按相邻两个字切成重叠的词元，所以会出现「码输」「错几」这样的组合，命中越多的片段排得越靠前。">
                （中文按相邻两字切分，ⓘ）
              </span>
            )}
          </p>
          <p className="muted small">
            向量模型 {trace.embedder} · 存储 {trace.store} · 每路召回 {trace.recall} 条
            {trace.reranker && <> · 重排器 {trace.reranker}</>}
            {trace.contextWindow ? <> · 上下文扩展 ±{trace.contextWindow} 块</> : null}
          </p>
          {trace.rewrittenQueries && trace.rewrittenQueries.length > 0 && (
            <p className="small">
              <span className="muted">扩展查询：</span>
              {trace.rewrittenQueries.map((q) => <span key={q} className="chip">{q}</span>)}
            </p>
          )}
          {trace.rewriteError && <div className="warnbox">模型改写失败，已退回规则改写：{trace.rewriteError}</div>}
          {trace.rerankError && <div className="warnbox">重排失败，已退回融合排序：{trace.rerankError}</div>}

          <h4>最终结果（{hits.length} 条）</h4>
          {hits.length === 0 && <p className="muted">没有结果。可以试试降低最低相关度，或换成混合检索。</p>}
          <ol className="small" style={{ paddingLeft: 18, margin: 0 }}>
            {hits.map((h) => (
              <li key={h.n}>
                <b>{h.title}</b> <span className="muted">{h.heading}</span> · 相关度 {h.score.toFixed(3)}
                {h.rerank !== undefined && <> · 重排分 {h.rerank.toFixed(3)}</>}
              </li>
            ))}
          </ol>

          <div className="row between" style={{ marginTop: 12 }}>
            <h4 style={{ margin: 0 }}>候选明细（{trace.candidates.length} 条）</h4>
            <label className="check small"><input type="checkbox" checked={onlyFinal} onChange={(e) => setOnlyFinal(e.target.checked)} />只看入选</label>
          </div>
          <div style={{ overflowX: 'auto' }}>
            <table>
              <thead>
                <tr>
                  <th>最终</th><th>文档 / 小节</th><th>片段（黄色为命中词）</th><th>向量</th><th>BM25</th><th>融合</th><th>覆盖率</th>
                  {trace.rerank !== 'none' && <th>重排</th>}
                  <th>说明</th>
                </tr>
              </thead>
              <tbody>
                {rows.map((c) => (
                  <tr key={c.chunkId} className={c.finalRank ? '' : 'dropped'}>
                    <td><Rank n={c.finalRank} top={trace.topK} /></td>
                    <td>{c.title}<br /><small className="muted">{c.heading}</small></td>
                    <td className="clip"><div><Highlight text={c.text} words={c.matched ?? []} /></div></td>
                    <td><Rank n={c.vectorRank} top={trace.topK} /> <small>{c.vector.toFixed(3)}</small></td>
                    <td><Rank n={c.keywordRank} top={trace.topK} /> <small>{c.bm25.toFixed(2)}</small></td>
                    <td><Rank n={c.fusionRank} top={trace.topK} /><ScoreBar v={c.rrf} max={maxRRF} /></td>
                    <td>{Math.round(c.coverage * 100)}%</td>
                    {trace.rerank !== 'none' && <td><Rank n={c.rerankRank} top={trace.topK} /> <small>{c.rerank === undefined ? '' : c.rerank.toFixed(3)}</small></td>}
                    <td className="small">{c.finalRank ? <span className="chip ok">入选</span> : <span className="muted">{c.dropped}</span>}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </>
      )}
    </section>
  )
}
