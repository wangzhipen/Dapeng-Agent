import type { ReactNode } from 'react'
import type { ChunkOptions } from '../../api'

export const MODE_NAME: Record<string, string> = { hybrid: '混合检索（RRF）', vector: '仅向量', keyword: '仅关键词（BM25）' }
export const RERANK_NAME: Record<string, string> = {
  none: '不重排',
  local: '本地规则重排',
  llm: '大模型打分重排',
  api: '重排模型（/rerank 接口）',
}
export const REWRITE_NAME: Record<string, string> = {
  none: '不改写',
  rules: '规则口语扩展（零成本）',
  llm: '大模型多查询改写（支持指代消解）',
}
export const WINDOW_NAME: Record<number, string> = {
  0: '关闭（仅命中块）',
  1: '前后各扩 1 块（同章节）',
  2: '前后各扩 2 块（同章节）',
}
export const STRATEGY_NAME: Record<string, string> = {
  heading: '按标题层级',
  sentence: '按句子聚合',
  fixed: '固定长度滑窗',
}
export const STRATEGY_HINT: Record<string, string> = {
  heading: '先按 Markdown 标题分节，节太长再按句子切，块带上所在小节标题。适合制度、手册这类结构清楚的文档。',
  sentence: '忽略标题，按句子把文本攒到目标长度为止。适合没有标题的长段落、聊天记录。',
  fixed: '去掉标题后按固定字数切，相邻块重叠一段。最简单，但可能把一句话切断。',
}

// Highlight 把文本里出现的词元标出来，方便看出检索命中了哪些字。
export function Highlight({ text, words }: { text: string; words: string[] }) {
  const ws = words.filter((w) => w.length > 0).sort((a, b) => b.length - a.length)
  if (ws.length === 0) return <>{text}</>
  const esc = ws.map((w) => w.replace(/[.*+?^${}()|[\]\\]/g, '\\$&'))
  const re = new RegExp(`(${esc.join('|')})`, 'gi')
  const parts: ReactNode[] = []
  let last = 0
  for (const m of text.matchAll(re)) {
    const i = m.index ?? 0
    if (i > last) parts.push(text.slice(last, i))
    parts.push(<mark key={i}>{m[0]}</mark>)
    last = i + m[0].length
  }
  if (last < text.length) parts.push(text.slice(last))
  return <>{parts}</>
}

export function Rank({ n, top }: { n: number; top?: number }) {
  if (!n) return <span className="rank none">-</span>
  return <span className={`rank ${top && n <= top ? 'top' : ''}`}>{n}</span>
}

export function ScoreBar({ v, max = 1 }: { v: number; max?: number }) {
  const w = Math.max(0, Math.min(1, max > 0 ? v / max : 0)) * 100
  return (
    <div className="scorebar">
      <span style={{ width: `${w}%` }} />
    </div>
  )
}

export function ChunkFields({ value, onChange, strategies, disabled }: { value: ChunkOptions; onChange: (c: ChunkOptions) => void; strategies: string[]; disabled?: boolean }) {
  return (
    <>
      <label className="field">
        切分策略
        <select value={value.strategy} disabled={disabled} onChange={(e) => onChange({ ...value, strategy: e.target.value })}>
          {strategies.map((s) => <option key={s} value={s}>{STRATEGY_NAME[s] ?? s}</option>)}
        </select>
      </label>
      <label className="field">
        每块最多字数
        <input type="number" min={50} max={4000} step={10} value={value.maxRunes} disabled={disabled} onChange={(e) => onChange({ ...value, maxRunes: Number(e.target.value) })} />
      </label>
      <label className="field">
        相邻块重叠字数
        <input type="number" min={0} max={1999} step={10} value={value.overlap} disabled={disabled} onChange={(e) => onChange({ ...value, overlap: Number(e.target.value) })} />
      </label>
    </>
  )
}

export const errText = (e: unknown) => (e as Error).message
