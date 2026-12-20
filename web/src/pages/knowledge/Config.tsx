import { useEffect, useState } from 'react'
import { api, chunkLabel, fmtTime, type KBConfig, type KBConfigView, type ReindexResult } from '../../api'
import { ChunkFields, MODE_NAME, RERANK_NAME, REWRITE_NAME, STRATEGY_HINT, WINDOW_NAME, errText } from './shared'
import { Loading } from '../../ui'

// ConfigPanel 保存本空间的切分与检索配置。改了切分要重建索引才会对已有文档生效。
export default function ConfigPanel({ cfg, canEdit, onSaved }: { cfg: KBConfigView | null; canEdit: boolean; onSaved: () => void }) {
  const [form, setForm] = useState<KBConfig | null>(null)
  const [reindex, setReindex] = useState(true)
  const [busy, setBusy] = useState(false)
  const [msg, setMsg] = useState('')
  const [err, setErr] = useState('')
  const [result, setResult] = useState<ReindexResult | null>(null)

  useEffect(() => {
    if (cfg)
      setForm({
        chunk: cfg.chunk,
        mode: cfg.mode,
        topK: cfg.topK,
        rerank: cfg.rerank,
        candidates: cfg.candidates,
        minScore: cfg.minScore,
        queryRewrite: cfg.queryRewrite ?? 'none',
        contextWindow: cfg.contextWindow ?? 0,
      })
  }, [cfg])
  if (!cfg || !form) return <section className="card"><Loading /></section>

  const set = (p: Partial<KBConfig>) => setForm({ ...form, ...p })
  const chunkDirty = chunkLabel(form.chunk) !== chunkLabel(cfg.chunk)

  const save = async () => {
    setBusy(true)
    setErr('')
    setMsg('')
    setResult(null)
    try {
      const r = await api.put<{ chunkChanged: boolean; reindex?: ReindexResult }>('/api/kb/config', { ...form, reindex })
      if (r.reindex) setResult(r.reindex)
      setMsg(r.chunkChanged && !r.reindex ? '已保存。切分配置改了，已有文档要重建索引后才会按新配置切分。' : '已保存')
      onSaved()
    } catch (e) {
      setErr(errText(e))
    } finally {
      setBusy(false)
    }
  }

  const rebuild = async () => {
    if (!confirm('按当前切分配置重建全部文档的索引？文档多时需要一些时间。')) return
    setBusy(true)
    setErr('')
    setMsg('')
    try {
      setResult(await api.post<ReindexResult>('/api/kb/reindex'))
      onSaved()
    } catch (e) {
      setErr(errText(e))
    } finally {
      setBusy(false)
    }
  }

  return (
    <section className="card">
      <h3>检索配置</h3>
      <p className="muted small">
        本空间的默认检索配置，问答、工作流和检索接口都按它执行。对话模型 {cfg.chatModel} · 向量模型 {cfg.embedder} · 存储 {cfg.store}
        {cfg.updatedBy && <> · 最近由 {cfg.updatedBy} 在 {fmtTime(cfg.updatedAt)} 修改</>}
      </p>
      {cfg.docsWithoutSource > 0 && (
        <div className="warnbox">有 {cfg.docsWithoutSource} 篇文档是在保存原文之前导入的，重建索引时会跳过。重新导入这些文档后就能按新配置切分。</div>
      )}

      <h4>切分</h4>
      <div className="inline-form">
        <ChunkFields value={form.chunk} onChange={(c) => set({ chunk: c })} strategies={cfg.strategies} disabled={!canEdit} />
      </div>
      <p className="muted small">{STRATEGY_HINT[form.chunk.strategy]}</p>

      <h4>召回与排序</h4>
      <div className="inline-form">
        <label className="field">
          召回方式
          <select value={form.mode} disabled={!canEdit} onChange={(e) => set({ mode: e.target.value })}>
            {Object.entries(MODE_NAME).map(([k, v]) => <option key={k} value={k}>{v}</option>)}
          </select>
        </label>
        <label className="field">
          重排
          <select value={form.rerank} disabled={!canEdit} onChange={(e) => set({ rerank: e.target.value })}>
            {cfg.rerankModes.map((m) => (
              <option key={m} value={m} disabled={m === 'api' && !cfg.apiRerank}>{RERANK_NAME[m] ?? m}{m === 'api' && !cfg.apiRerank ? '（先在平台管理里配置重排模型）' : ''}</option>
            ))}
          </select>
        </label>
        <label className="field">
          取前 K 条
          <input type="number" min={1} max={20} value={form.topK} disabled={!canEdit} onChange={(e) => set({ topK: Number(e.target.value) })} />
        </label>
        <label className="field">
          送去重排的候选数
          <input type="number" min={1} max={50} value={form.candidates} disabled={!canEdit || form.rerank === 'none'} onChange={(e) => set({ candidates: Number(e.target.value) })} />
        </label>
        <label className="field">
          最低相关度
          <input type="number" min={0} max={0.99} step={0.05} value={form.minScore} disabled={!canEdit} onChange={(e) => set({ minScore: Number(e.target.value) })} />
        </label>
        <label className="field">
          查询改写
          <select value={form.queryRewrite ?? 'none'} disabled={!canEdit} onChange={(e) => set({ queryRewrite: e.target.value })}>
            {(cfg.rewriteModes ?? ['none', 'rules', 'llm']).map((m) => (
              <option key={m} value={m}>{REWRITE_NAME[m] ?? m}</option>
            ))}
          </select>
        </label>
        <label className="field">
          上下文扩展
          <select value={form.contextWindow ?? 0} disabled={!canEdit} onChange={(e) => set({ contextWindow: Number(e.target.value) })}>
            {[0, 1, 2].map((w) => (
              <option key={w} value={w}>{WINDOW_NAME[w]}</option>
            ))}
          </select>
        </label>
      </div>
      <p className="muted small">
        查询改写可把口语问法或多轮追问扩展为书面检索句提升召回；上下文扩展会把命中块与同章节相邻块自动去重叠拼接，避免条款被切在块边界。
      </p>
      <p className="muted small">
        本地规则重排按问题词覆盖率和小节标题打分，不花钱；大模型打分重排用当前对话模型给候选打 0~10 分，多一次模型调用；重排模型走 OpenAI 兼容的 /rerank 接口（如 bge-reranker、Jina、Cohere 兼容服务）。
      </p>

      {err && <p className="error">{err}</p>}
      {msg && <div className="okbox">{msg}</div>}
      {result && (
        <div className="okbox">
          已按 {chunkLabel(result.chunk)} 重建 {result.rebuilt.length} 篇文档，共 {result.chunks} 块。
          {result.missing.length > 0 && <> 跳过 {result.missing.length} 篇没有原文的文档：{result.missing.join('、')}</>}
        </div>
      )}
      {canEdit ? (
        <div className="row between">
          <button onClick={rebuild} disabled={busy}>按当前配置重建索引</button>
          <div className="row">
            {chunkDirty && <label className="check small"><input type="checkbox" checked={reindex} onChange={(e) => setReindex(e.target.checked)} />保存后立即重建索引</label>}
            <button className="primary" onClick={save} disabled={busy}>{busy ? '处理中…' : '保存'}</button>
          </div>
        </div>
      ) : (
        <p className="muted small">只有空间管理员可以修改检索配置。</p>
      )}
    </section>
  )
}
