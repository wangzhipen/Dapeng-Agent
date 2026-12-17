// 轻量 Markdown 渲染：大模型的回答、工作流输出常用标题、加粗、列表、表格、代码块。
// 直接生成 React 元素，不拼 HTML，模型或文档里夹带的 <script> 等标签只会原样显示成文字。
// 只支持常用语法；不认识的写法按普通文字显示，不会丢内容。
import type { ReactNode } from 'react'

type Block =
  | { kind: 'heading'; level: number; text: string }
  | { kind: 'para'; lines: string[] }
  | { kind: 'list'; ordered: boolean; start: number; items: string[] }
  | { kind: 'code'; lang: string; text: string }
  | { kind: 'quote'; lines: string[] }
  | { kind: 'table'; head: string[]; rows: string[][] }
  | { kind: 'hr' }

const reHeading = /^(#{1,6})\s+(.*)$/
const reUl = /^\s*[-*+]\s+(.*)$/
const reOl = /^\s*(\d{1,3})[.)]\s+(.*)$/
const reFence = /^\s*(```|~~~)\s*([\w+-]*)\s*$/
const reHr = /^\s*([-*_])(\s*\1){2,}\s*$/
const reTableSep = /^\s*\|?\s*:?-{2,}:?\s*(\|\s*:?-{2,}:?\s*)*\|?\s*$/

function splitRow(line: string): string[] {
  let s = line.trim()
  if (s.startsWith('|')) s = s.slice(1)
  if (s.endsWith('|') && !s.endsWith('\\|')) s = s.slice(0, -1)
  return s.split(/(?<!\\)\|/).map((c) => c.trim().replace(/\\\|/g, '|'))
}

export function parseBlocks(src: string): Block[] {
  const lines = src.replace(/\r\n?/g, '\n').split('\n')
  const out: Block[] = []
  let i = 0
  while (i < lines.length) {
    const line = lines[i]
    if (!line.trim()) {
      i++
      continue
    }
    const fence = line.match(reFence)
    if (fence) {
      const body: string[] = []
      i++
      while (i < lines.length && !lines[i].trim().startsWith(fence[1])) body.push(lines[i++])
      i++ // 跳过结束的 ```（没有结束标记时一直到末尾）
      out.push({ kind: 'code', lang: fence[2], text: body.join('\n') })
      continue
    }
    const h = line.match(reHeading)
    if (h) {
      out.push({ kind: 'heading', level: h[1].length, text: h[2].replace(/\s*#+\s*$/, '') })
      i++
      continue
    }
    if (reHr.test(line)) {
      out.push({ kind: 'hr' })
      i++
      continue
    }
    if (line.includes('|') && i + 1 < lines.length && reTableSep.test(lines[i + 1])) {
      const head = splitRow(line)
      const rows: string[][] = []
      i += 2
      while (i < lines.length && lines[i].includes('|') && lines[i].trim()) rows.push(splitRow(lines[i++]))
      out.push({ kind: 'table', head, rows })
      continue
    }
    if (/^\s*>/.test(line)) {
      const body: string[] = []
      while (i < lines.length && /^\s*>/.test(lines[i])) body.push(lines[i++].replace(/^\s*>\s?/, ''))
      out.push({ kind: 'quote', lines: body })
      continue
    }
    const ul = line.match(reUl)
    const ol = line.match(reOl)
    if (ul || ol) {
      const ordered = !ul
      const items: string[] = []
      const start = ol ? Number(ol[1]) : 1
      while (i < lines.length) {
        const l = lines[i]
        const m = ordered ? l.match(reOl) : l.match(reUl)
        if (m) {
          items.push(ordered ? m[2] : m[1])
          i++
        } else if (l.trim() && /^\s{2,}/.test(l) && items.length) {
          items[items.length - 1] += '\n' + l.trim() // 列表项的续行
          i++
        } else break
      }
      out.push({ kind: 'list', ordered, start, items })
      continue
    }
    const para: string[] = []
    while (i < lines.length && lines[i].trim() && !reFence.test(lines[i]) && !reHeading.test(lines[i]) && !reUl.test(lines[i]) && !reOl.test(lines[i]) && !/^\s*>/.test(lines[i])) {
      if (lines[i].includes('|') && i + 1 < lines.length && reTableSep.test(lines[i + 1])) break
      para.push(lines[i++])
    }
    if (para.length === 0) para.push(lines[i++]) // 保底，避免死循环
    out.push({ kind: 'para', lines: para })
  }
  return out
}

// 行内：`代码`、**加粗**、*斜体*、~~删除线~~、[文字](https://链接)、裸链接
const reInline = /(`[^`\n]+`)|(\*\*[^*\n]+?\*\*|__[^_\n]+?__)|(~~[^~\n]+?~~)|(\*[^*\s][^*\n]*?\*)|(\[[^\]\n]+\]\((https?:\/\/[^)\s]+)\))|(https?:\/\/[^\s<>()（）]+[^\s<>()（）.,;:!?，。；：！？、])/g

export function inline(text: string, key = 'i'): ReactNode[] {
  const out: ReactNode[] = []
  let last = 0
  let n = 0
  for (const m of text.matchAll(reInline)) {
    const at = m.index ?? 0
    if (at > last) out.push(text.slice(last, at))
    const k = `${key}-${n++}`
    const s = m[0]
    if (m[1]) out.push(<code key={k}>{s.slice(1, -1)}</code>)
    else if (m[2]) out.push(<strong key={k}>{inline(s.slice(2, -2), k)}</strong>)
    else if (m[3]) out.push(<del key={k}>{inline(s.slice(2, -2), k)}</del>)
    else if (m[4]) out.push(<em key={k}>{inline(s.slice(1, -1), k)}</em>)
    else if (m[5]) {
      const label = s.slice(1, s.indexOf(']('))
      out.push(<a key={k} href={m[6]} target="_blank" rel="noopener noreferrer nofollow">{label}</a>)
    } else if (m[7]) out.push(<a key={k} href={s} target="_blank" rel="noopener noreferrer nofollow">{s}</a>)
    last = at + s.length
  }
  if (last < text.length) out.push(text.slice(last))
  return out
}

function withBreaks(lines: string[], key: string): ReactNode[] {
  const out: ReactNode[] = []
  lines.forEach((l, i) => {
    if (i > 0) out.push(<br key={`${key}-br${i}`} />)
    out.push(...inline(l, `${key}-${i}`))
  })
  return out
}

// plainText 去掉 Markdown 标记，给表格里的摘要、预览用（只显示几行，不需要排版）。
export function plainText(src: string): string {
  return src
    .replace(/```[\w+-]*\n?/g, '')
    .replace(/^\s{0,3}#{1,6}\s+/gm, '')
    .replace(/^\s*>\s?/gm, '')
    .replace(/^\s*\|?\s*:?-{2,}.*$/gm, '')
    .replace(/\*\*([^*\n]+?)\*\*|__([^_\n]+?)__/g, '$1$2')
    .replace(/~~([^~\n]+?)~~/g, '$1')
    .replace(/`([^`\n]+)`/g, '$1')
    .replace(/\[([^\]\n]+)\]\((https?:\/\/[^)\s]+)\)/g, '$1')
    .replace(/\n{3,}/g, '\n\n')
    .trim()
}

export default function Markdown({ text, className }: { text: string; className?: string }) {
  const blocks = parseBlocks(text)
  return (
    <div className={className ? `md ${className}` : 'md'}>
      {blocks.map((b, i) => {
        const k = `b${i}`
        switch (b.kind) {
          case 'heading': {
            const H = (`h${Math.min(b.level + 2, 6)}`) as 'h3' | 'h4' | 'h5' | 'h6' // 回答里的标题比页面标题小一号
            return <H key={k}>{inline(b.text, k)}</H>
          }
          case 'para':
            return <p key={k}>{withBreaks(b.lines, k)}</p>
          case 'list':
            return b.ordered ? (
              <ol key={k} start={b.start}>{b.items.map((it, j) => <li key={j}>{withBreaks(it.split('\n'), `${k}-${j}`)}</li>)}</ol>
            ) : (
              <ul key={k}>{b.items.map((it, j) => <li key={j}>{withBreaks(it.split('\n'), `${k}-${j}`)}</li>)}</ul>
            )
          case 'code':
            return <pre key={k} className="md-code"><code>{b.text}</code></pre>
          case 'quote':
            return <blockquote key={k}>{withBreaks(b.lines, k)}</blockquote>
          case 'hr':
            return <hr key={k} />
          case 'table':
            return (
              <div key={k} className="md-table">
                <table>
                  <thead><tr>{b.head.map((c, j) => <th key={j}>{inline(c, `${k}-h${j}`)}</th>)}</tr></thead>
                  <tbody>
                    {b.rows.map((r, ri) => (
                      <tr key={ri}>{b.head.map((_, j) => <td key={j}>{inline(r[j] ?? '', `${k}-${ri}-${j}`)}</td>)}</tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )
        }
      })}
    </div>
  )
}
