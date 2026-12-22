import { useState } from 'react'
import { plainText } from '../../Markdown'
import { chunkLabel, pct, type CaseResult, type ChunkingResult, type EvalSummary, type RetrievalResult } from '../../api'

export const CHECK: Record<string, string> = {
  tool: '工具选择',
  retrieval: '检索召回',
  keywords: '关键词',
  citation: '引用',
  refusal: '正确拒答',
  no_false_refusal: '不误拒',
  faithful: '忠实度',
}

export const KIND_NAME: Record<string, string> = { prompt: '提示词', retrieval: '检索方式', chunking: '切分策略' }

const bestOf = (vals: number[]) => Math.max(...vals)

// PromptTable 对比几个提示词版本的总体指标，最好的一列加粗。
export function PromptTable({ sums }: { sums: EvalSummary[] }) {
  const keys = Array.from(new Set(sums.flatMap((s) => Object.keys(s.metrics ?? {}))))
  const top = bestOf(sums.map((s) => s.avgScore))
  return (
    <div className="table-wrap">
      <table className="compare">
        <thead>
          <tr><th>指标</th>{sums.map((s) => <th key={s.promptVersion}>{s.promptVersion}{s.avgScore === top && sums.length > 1 ? ' ★' : ''}</th>)}</tr>
        </thead>
        <tbody>
          <tr><td>通过率</td>{sums.map((s) => <td key={s.promptVersion}><b>{pct(s.passRate)}</b></td>)}</tr>
          <tr><td>平均得分</td>{sums.map((s) => <td key={s.promptVersion}>{s.avgScore.toFixed(3)}</td>)}</tr>
          {keys.map((k) => (
            <tr key={k}><td>{CHECK[k] ?? k}</td>{sums.map((s) => <td key={s.promptVersion}>{s.metrics[k] === undefined ? '-' : pct(s.metrics[k])}</td>)}</tr>
          ))}
          <tr><td>平均延迟</td>{sums.map((s) => <td key={s.promptVersion}>{Math.round(s.avgLatencyMs)} ms</td>)}</tr>
          <tr><td>平均 token</td>{sums.map((s) => <td key={s.promptVersion}>{Math.round(s.avgTokens)}</td>)}</tr>
        </tbody>
      </table>
    </div>
  )
}

// PromptChanges 列出两个版本之间结论变了的用例：哪些修好了，哪些改坏了。
export function PromptChanges({ sums }: { sums: EvalSummary[] }) {
  const [base, setBase] = useState(0)
  const [cand, setCand] = useState(sums.length - 1)
  if (sums.length < 2) return null
  const a = new Map(sums[base].results.map((r) => [r.id, r]))
  const rows: { id: string; question: string; from: CaseResult; to: CaseResult }[] = []
  for (const r of sums[cand].results) {
    const old = a.get(r.id)
    if (old && (old.pass !== r.pass || Math.abs(old.score - r.score) >= 0.2)) rows.push({ id: r.id, question: r.question, from: old, to: r })
  }
  const up = rows.filter((r) => r.to.score > r.from.score).length
  return (
    <>
      <div className="row">
        <h4 style={{ margin: 0 }}>版本间变化</h4>
        <select value={base} onChange={(e) => setBase(Number(e.target.value))}>
          {sums.map((s, i) => <option key={i} value={i}>{s.promptVersion}</option>)}
        </select>
        →
        <select value={cand} onChange={(e) => setCand(Number(e.target.value))}>
          {sums.map((s, i) => <option key={i} value={i}>{s.promptVersion}</option>)}
        </select>
        <span className="muted small">变好 {up} 条，变差 {rows.length - up} 条</span>
      </div>
      {rows.length === 0 ? (
        <p className="muted small">两个版本在每条用例上的结论都一样。</p>
      ) : (
        <div className="table-wrap">
          <table>
            <thead><tr><th>变化</th><th>用例</th><th>问题</th><th>得分</th><th>没过的检查项</th></tr></thead>
            <tbody>
              {rows.map((r) => {
                const better = r.to.score > r.from.score
                const failed = Object.entries(r.to.checks).filter(([, v]) => v < 1).map(([k]) => CHECK[k] ?? k)
                return (
                  <tr key={r.id} className={better ? '' : 'fail'}>
                    <td className={`delta nowrap ${better ? 'up' : 'down'}`}>{better ? '变好' : '变差'}</td>
                    <td className="nowrap"><code>{r.id}</code></td>
                    <td>{r.question}</td>
                    <td className="nowrap">{r.from.score.toFixed(2)} → <b>{r.to.score.toFixed(2)}</b></td>
                    <td className="small">{failed.join('、') || '-'}</td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      )}
    </>
  )
}

export function CaseTable({ results }: { results: CaseResult[] }) {
  return (
    <div className="table-wrap">
      <table>
        <thead><tr><th></th><th>用例</th><th>问题</th><th>检查项</th><th>回答</th></tr></thead>
        <tbody>
          {results.map((r) => (
            <tr key={r.id} className={r.pass ? '' : 'fail'}>
              <td className="nowrap">{r.pass ? '✓' : '✗'}</td>
              <td className="nowrap"><code>{r.id}</code></td>
              <td>{r.question}</td>
              <td>
                {Object.entries(r.checks).map(([k, v]) => (
                  <span key={k} className={`chip ${v >= 1 ? 'ok' : v > 0 ? 'mid' : 'bad'}`}>{CHECK[k] ?? k} {Math.round(v * 100)}</span>
                ))}
                {r.error && <div className="error small">{r.error}</div>}
                {r.verdict?.reason && <div className="muted small">评审：{r.verdict.reason}</div>}
                {r.verdict?.issues?.map((s) => <div key={s} className="error small">无依据：{s}</div>)}
                {r.verdict?.error && <div className="muted small">评审失败：{r.verdict.error}</div>}
                {r.unverified?.length ? <div className="muted small">资料里找不到的数字：{r.unverified.join('、')}</div> : null}
              </td>
              <td className="clip"><div>{plainText(r.answer)}</div></td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}

// RetrievalTable 对比几种检索方式（或切分策略）的召回指标。
export function RetrievalTable({ rows, chunking, selected, onSelect }: { rows: (RetrievalResult | ChunkingResult)[]; chunking?: boolean; selected?: number; onSelect?: (i: number) => void }) {
  if (rows.length === 0) return null
  const top = bestOf(rows.filter((r) => !r.error).map((r) => r.mrr))
  const evidence = rows.some((r) => r.evidenceCases > 0)
  return (
    <div className="table-wrap">
      <table>
        <thead>
          <tr>
            <th>{chunking ? '切分配置' : '检索方式'}</th>
            {chunking && <><th>块数</th><th>平均字数</th></>}
            <th>Recall@{rows[0].k}</th><th>Hit@1</th><th>MRR</th>
            {evidence && <th>原文召回</th>}
            <th>平均耗时</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((r, i) => {
            const c = r as ChunkingResult
            return (
              <tr key={r.label} className={`${selected === i ? 'selected' : ''} ${r.mrr === top && rows.length > 1 && !r.error ? 'best' : ''}`} onClick={() => onSelect?.(i)} style={{ cursor: onSelect ? 'pointer' : 'default' }}>
                <td className="nowrap">{chunking ? chunkLabel(c.chunk) : r.label}{r.mrr === top && rows.length > 1 && !r.error ? ' ★' : ''}</td>
                {chunking && <><td className="nowrap">{c.chunks}</td><td className="nowrap">{Math.round(c.avgRunes)}</td></>}
                {r.error ? (
                  <td colSpan={evidence ? 5 : 4} className="error small">{r.error}</td>
                ) : (
                  <>
                    <td className="nowrap">{pct(r.recallAtK)}</td>
                    <td className="nowrap">{pct(r.hitAt1)}</td>
                    <td className="nowrap">{r.mrr.toFixed(3)}</td>
                    {evidence && <td className="nowrap">{r.evidenceCases ? pct(r.evidenceRecall) : '-'}</td>}
                    <td className="nowrap">{r.avgLatencyMs.toFixed(1)} ms</td>
                  </>
                )}
              </tr>
            )
          })}
        </tbody>
      </table>
    </div>
  )
}

// MissTable 列出某种方式下没排在第一的问题，调试时从这些问题入手。
export function MissTable({ r }: { r: RetrievalResult }) {
  const [all, setAll] = useState(false)
  const rows = (r.perCase ?? []).filter((c) => all || c.rank !== 1 || (r.evidenceCases > 0 && c.evidence < 1))
  return (
    <>
      <div className="row between">
        <h4 style={{ margin: 0 }}>{r.label} 的逐题结果</h4>
        <label className="check small"><input type="checkbox" checked={all} onChange={(e) => setAll(e.target.checked)} />显示全部</label>
      </div>
      {rows.length === 0 ? (
        <p className="muted small">每道题的期望文档都排在第一{r.evidenceCases > 0 ? '，期望原文也都召回了' : ''}。</p>
      ) : (
        <div className="table-wrap">
          <table>
            <thead><tr><th>名次</th><th>问题</th><th>期望文档</th>{r.evidenceCases > 0 && <th>原文</th>}<th>实际前 {r.k} 条</th></tr></thead>
            <tbody>
              {rows.map((c) => (
                <tr key={c.id} className={c.rank === 0 ? 'fail' : ''}>
                  <td className="nowrap">{c.rank || '未召回'}</td>
                  <td>{c.question}</td>
                  <td className="small">{c.expected.join('、')}</td>
                  {r.evidenceCases > 0 && <td className="nowrap">{pct(c.evidence)}</td>}
                  <td className="small">{c.got.map((g, i) => <div key={i} className={c.expected.includes(g) ? '' : 'muted'}>{i + 1}. {g}</div>)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </>
  )
}
