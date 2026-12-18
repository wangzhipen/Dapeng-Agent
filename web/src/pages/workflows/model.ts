// 工作流编辑器的数据模型：节点类型说明、画布上的连线、和保存格式之间的转换。
import type { IconName } from '../../ui'
import type { WorkflowDef, WorkflowStep } from '../../api'

export interface NodeMeta {
  label: string
  icon: IconName
  tone: 'blue' | 'violet' | 'teal' | 'amber' | 'green' | 'gray' | 'rose'
  desc: string
  make: () => Omit<WorkflowStep, 'id'>
}

export const NODE_TYPES: Record<string, NodeMeta> = {
  llm: { label: '大模型', icon: 'sparkle', tone: 'violet', desc: '让大模型生成、总结或抽取信息', make: () => ({ type: 'llm', prompt: '' }) },
  retrieve: { label: '知识检索', icon: 'database', tone: 'teal', desc: '从知识库检索相关片段', make: () => ({ type: 'retrieve', query: '', topK: 4 }) },
  agent: { label: '智能体', icon: 'chat', tone: 'violet', desc: '把问题交给某个智能体处理', make: () => ({ type: 'agent', agent: '', question: '' }) },
  tool: { label: '工具', icon: 'tool', tone: 'blue', desc: '调用业务系统或运维面板的工具', make: () => ({ type: 'tool', tool: '', args: {} }) },
  http: { label: 'HTTP 请求', icon: 'globe', tone: 'blue', desc: '调用外部接口', make: () => ({ type: 'http', method: 'GET', url: '' }) },
  condition: { label: '条件分支', icon: 'branch', tone: 'amber', desc: '按条件走不同的分支', make: () => ({ type: 'condition', if: '' }) },
  loop: { label: '循环', icon: 'repeat', tone: 'amber', desc: '对列表的每一项运行一个步骤', make: () => ({ type: 'loop', items: '', do: { id: '', type: 'code', code: 'return item' } }) },
  code: { label: '代码', icon: 'code', tone: 'gray', desc: '用 JavaScript 处理数据', make: () => ({ type: 'code', code: 'return inputs' }) },
  set: { label: '变量', icon: 'edit', tone: 'gray', desc: '设置后面要用的变量', make: () => ({ type: 'set', vars: { name: '' } }) },
  notify: { label: '发送通知', icon: 'send', tone: 'teal', desc: '发到企业微信、钉钉、飞书群或 Webhook', make: () => ({ type: 'notify', channel: '', title: '', message: '' }) },
  approval: { label: '人工审批', icon: 'hand', tone: 'rose', desc: '停下来等人确认', make: () => ({ type: 'approval', message: '' }) },
  end: { label: '结束', icon: 'flag', tone: 'green', desc: '结束流程并给出结果', make: () => ({ type: 'end', output: '' }) },
}

export const PALETTE_GROUPS: { title: string; types: string[] }[] = [
  { title: 'AI', types: ['llm', 'retrieve', 'agent'] },
  { title: '集成', types: ['tool', 'http', 'notify'] },
  { title: '逻辑', types: ['condition', 'loop', 'code', 'set'] },
  { title: '流程', types: ['approval', 'end'] },
]

export const LOOP_BODY_TYPES = ['code', 'set', 'llm', 'retrieve', 'agent', 'tool', 'http']

export const NODE_W = 220
export const NODE_H = 68
export const START = '__start'

/** 一条连线。kind 是条件分支的出口（then / else），其他节点是 next。 */
export interface Edge {
  from: string
  to: string
  kind: 'next' | 'then' | 'else'
}

/** 编辑器里的草稿：每个步骤的跳转都写明，没有连线就表示结束。 */
export interface Draft {
  def: WorkflowDef
}

export function meta(type: string): NodeMeta {
  return NODE_TYPES[type] ?? { label: type, icon: 'circle', tone: 'gray', desc: '', make: () => ({ type }) }
}

const terminal = (s: WorkflowStep) => s.type === 'end'

/** 读入的定义：把「没写 next 就走下一步」变成明确的连线，并补上位置。 */
export function normalize(d: WorkflowDef): WorkflowDef {
  const steps = (d.steps ?? []).map((s) => ({ ...s }))
  steps.forEach((s, i) => {
    const after = steps[i + 1]?.id ?? ''
    const fix = (t: string | undefined, fallback: string) => (t === 'end' ? '' : t === undefined || t === '' ? fallback : t)
    if (s.type === 'condition') {
      s.then = fix(s.then, '')
      s.else = fix(s.else, after)
    } else if (!terminal(s)) {
      s.next = fix(s.next, after)
    }
  })
  const out = { ...d, inputs: d.inputs ?? [], steps }
  if (steps.some((s) => !s.position)) return layout(out)
  return out
}

/** 保存前：按连线顺序排步骤，去掉和顺序一致的 next，空的出口写成 end。 */
export function serialize(d: WorkflowDef): WorkflowDef {
  const byId = new Map(d.steps.map((s) => [s.id, s]))
  const order: WorkflowStep[] = []
  const seen = new Set<string>()
  const visit = (id: string | undefined) => {
    const queue = id ? [id] : []
    while (queue.length) {
      const cur = queue.shift()!
      if (seen.has(cur) || !byId.has(cur)) continue
      seen.add(cur)
      const s = byId.get(cur)!
      order.push(s)
      for (const t of [s.next, s.then, s.else]) if (t) queue.push(t)
    }
  }
  visit(d.steps[0]?.id)
  for (const s of d.steps) if (!seen.has(s.id)) visit(s.id)

  const steps = order.map((s, i) => {
    const after = order[i + 1]?.id
    const out: WorkflowStep = clean({ ...s })
    const last = i === order.length - 1
    if (s.type === 'condition') {
      out.then = s.then || 'end'
      if (!s.else) out.else = last ? undefined : 'end'
      else if (s.else === after) out.else = undefined
      delete out.next
    } else if (terminal(s)) {
      delete out.next
    } else if (!s.next) {
      out.next = last ? undefined : 'end'
    } else if (s.next === after) {
      delete out.next
    }
    return clean(out)
  })
  return { ...d, steps }
}

function clean<T extends object>(o: T): T {
  const x = o as Record<string, unknown>
  for (const k of Object.keys(x)) if (x[k] === undefined || x[k] === '') delete x[k]
  return o
}

export function edgesOf(d: WorkflowDef): Edge[] {
  const ids = new Set(d.steps.map((s) => s.id))
  const out: Edge[] = []
  if (d.steps[0]) out.push({ from: START, to: d.steps[0].id, kind: 'next' })
  for (const s of d.steps) {
    if (s.type === 'condition') {
      if (s.then && ids.has(s.then)) out.push({ from: s.id, to: s.then, kind: 'then' })
      if (s.else && ids.has(s.else)) out.push({ from: s.id, to: s.else, kind: 'else' })
    } else if (s.next && ids.has(s.next)) {
      out.push({ from: s.id, to: s.next, kind: 'next' })
    }
  }
  return out
}

/** 起点节点的位置：第一个步骤上方。 */
export function startPos(d: WorkflowDef): { x: number; y: number } {
  const p = d.steps[0]?.position ?? { x: 80, y: 140 }
  return { x: p.x, y: p.y - 120 }
}

/** 自动排版：按连线层次从上往下排。 */
export function layout(d: WorkflowDef): WorkflowDef {
  const edges = edgesOf(d).filter((e) => e.from !== START)
  const depth = new Map<string, number>()
  const first = d.steps[0]?.id
  if (first) {
    const queue: [string, number][] = [[first, 0]]
    while (queue.length) {
      const [id, n] = queue.shift()!
      if (depth.has(id) && depth.get(id)! >= n) continue
      if (n > d.steps.length) continue // 有环时不要无限加深
      depth.set(id, n)
      for (const e of edges) if (e.from === id) queue.push([e.to, n + 1])
    }
  }
  let extra = Math.max(0, ...depth.values()) + 1
  for (const s of d.steps) if (!depth.has(s.id)) depth.set(s.id, extra++)
  const rows = new Map<number, string[]>()
  for (const s of d.steps) {
    const n = depth.get(s.id)!
    rows.set(n, [...(rows.get(n) ?? []), s.id])
  }
  const pos = new Map<string, { x: number; y: number }>()
  for (const [n, ids] of rows) {
    const width = ids.length * (NODE_W + 40) - 40
    ids.forEach((id, i) => pos.set(id, { x: 80 + i * (NODE_W + 40) - width / 2 + NODE_W / 2 + 160, y: 140 + n * 120 }))
  }
  return { ...d, steps: d.steps.map((s) => ({ ...s, position: pos.get(s.id) })) }
}

export function uniqueId(d: WorkflowDef, type: string): string {
  const base = type.replace(/[^a-z]/g, '') || 'step'
  const ids = new Set(d.steps.map((s) => s.id))
  for (let i = 1; ; i++) if (!ids.has(`${base}${i}`)) return `${base}${i}`
}

/** 改步骤 id 时，把所有指向它的跳转和 {{steps.旧id}} 引用一起改掉。 */
export function renameStep(d: WorkflowDef, from: string, to: string): WorkflowDef {
  const re = new RegExp(`\\{\\{\\s*steps\\.${from.replace(/[-]/g, '\\-')}\\b`, 'g')
  const fix = (v: unknown): unknown => {
    if (typeof v === 'string') return v.replace(re, `{{steps.${to}`)
    if (Array.isArray(v)) return v.map(fix)
    if (v && typeof v === 'object') return Object.fromEntries(Object.entries(v).map(([k, x]) => [k, fix(x)]))
    return v
  }
  const steps = d.steps.map((s) => {
    const n = fix({ ...s }) as WorkflowStep
    if (s.id === from) n.id = to
    for (const k of ['next', 'then', 'else'] as const) if (s[k] === from) n[k] = to
    n.position = s.position
    return n
  })
  return { ...d, steps, output: fix(d.output) as string | undefined }
}

/** 删除步骤：指向它的连线改为指向它原来的下一步（条件分支例外，连线直接去掉）。 */
export function removeStep(d: WorkflowDef, id: string): WorkflowDef {
  const gone = d.steps.find((s) => s.id === id)
  const heir = gone && gone.type !== 'condition' && gone.type !== 'end' ? gone.next ?? '' : ''
  const steps = d.steps
    .filter((s) => s.id !== id)
    .map((s) => {
      const n = { ...s }
      if (n.next === id) n.next = heir
      if (n.then === id) n.then = ''
      if (n.else === id) n.else = ''
      return n
    })
  // 删掉的是第一步时，让它的下一步成为第一步
  if (d.steps[0]?.id === id && heir) {
    const i = steps.findIndex((s) => s.id === heir)
    if (i > 0) steps.unshift(...steps.splice(i, 1))
  }
  return { ...d, steps }
}

/** 在 after 后面插入一个新步骤，原来 after 的下一步接到新步骤后面。after 为空时接在起点后。 */
export function insertStep(d: WorkflowDef, type: string, after: string | null, at?: { x: number; y: number }): [WorkflowDef, string] {
  const id = uniqueId(d, type)
  const step: WorkflowStep = { id, ...meta(type).make() }
  if (step.type === 'loop' && step.do) step.do = { ...step.do, id: `${id}_do` }
  const prev = after ? d.steps.find((s) => s.id === after) : undefined
  const base = prev?.position ?? startPos(d)
  step.position = at ?? { x: base.x, y: base.y + 120 }
  let steps = d.steps.map((s) => ({ ...s }))
  if (at && !after) {
    return [{ ...d, steps: [...steps, step] }, id]
  }
  if (prev && prev.type === 'end' && step.type !== 'end') {
    // 选中的是结束节点：新节点插到它前面，原来连到结束的线改连新节点
    step.position = { ...(prev.position ?? base) }
    if (step.type === 'condition') step.then = prev.id
    else step.next = prev.id
    const to = (v?: string) => (v === prev.id ? id : v)
    steps = steps.map((s) => (s.type === 'end' ? s : { ...s, next: to(s.next), then: to(s.then), else: to(s.else) }))
    steps = shiftBelow(steps, step.position.y, id)
    steps.splice(steps.findIndex((s) => s.id === prev.id), 0, step)
    return [{ ...d, steps }, id]
  }
  if (prev && prev.type !== 'condition' && prev.type !== 'end') {
    if (step.type !== 'condition' && step.type !== 'end') step.next = prev.next ?? ''
    else if (step.type === 'condition') step.then = prev.next ?? ''
    steps = steps.map((s) => (s.id === prev.id ? { ...s, next: id } : s))
    // 把后面的节点往下挪，给新节点让位
    steps = shiftBelow(steps, step.position.y, id)
  } else if (prev && prev.type === 'condition') {
    if (!prev.then) steps = steps.map((s) => (s.id === prev.id ? { ...s, then: id } : s))
    else if (!prev.else) steps = steps.map((s) => (s.id === prev.id ? { ...s, else: id } : s))
  } else if (!after) {
    const first = steps[0]
    if (first) {
      if (step.type === 'condition') step.then = first.id
      else if (step.type !== 'end') step.next = first.id
      step.position = { ...startPos(d), y: startPos(d).y + 120 }
      steps = shiftBelow(steps, step.position.y, id)
    }
    return [{ ...d, steps: [step, ...steps] }, id]
  }
  const i = steps.findIndex((s) => s.id === after)
  steps.splice(i + 1, 0, step)
  return [{ ...d, steps }, id]
}

function shiftBelow(steps: WorkflowStep[], y: number, except: string): WorkflowStep[] {
  return steps.map((s) => (s.id !== except && s.position && s.position.y >= y - 10 ? { ...s, position: { ...s.position, y: s.position.y + 120 } } : s))
}

/** 设置一条连线；from 为起点时把目标挪到第一个。 */
export function connect(d: WorkflowDef, from: string, to: string, kind: Edge['kind']): WorkflowDef {
  if (from === to) return d
  if (from === START) {
    const i = d.steps.findIndex((s) => s.id === to)
    if (i <= 0) return d
    const steps = [...d.steps]
    steps.unshift(...steps.splice(i, 1))
    return { ...d, steps }
  }
  return { ...d, steps: d.steps.map((s) => (s.id === from ? { ...s, [kind]: to } : s)) }
}

export function disconnect(d: WorkflowDef, e: Edge): WorkflowDef {
  if (e.from === START) return d
  return { ...d, steps: d.steps.map((s) => (s.id === e.from ? { ...s, [e.kind]: '' } : s)) }
}

/** 某个步骤之前能引用的变量：输入、它前面（沿连线能到它）的步骤、循环里的 item。 */
export function refsFor(d: WorkflowDef, id: string | null, inLoop = false): string[] {
  const out = (d.inputs ?? []).map((i) => `inputs.${i.name}`)
  const edges = edgesOf(d)
  const before = new Set<string>()
  const queue = id ? [id] : []
  while (queue.length) {
    const cur = queue.shift()!
    for (const e of edges) if (e.to === cur && e.from !== START && !before.has(e.from)) {
      before.add(e.from)
      queue.push(e.from)
    }
  }
  for (const s of d.steps) if (before.has(s.id)) out.push(`steps.${s.id}`)
  if (!id) for (const s of d.steps) out.push(`steps.${s.id}`)
  if (inLoop) out.unshift('item', 'index')
  return out
}

/** 空白流程：只有一个结束节点，保证新建后就是一个能保存的完整流程。 */
export function blank(id: string, name: string): WorkflowDef {
  return { id, name, description: '', inputs: [], steps: [{ id: 'end1', name: '结束', type: 'end', output: '' }] }
}

/** 定时规则的三种写法。 */
export type SchedKind = 'none' | 'every' | 'daily' | 'weekdays' | 'custom'
export function parseSchedule(s: string | undefined): { kind: SchedKind; value: string } {
  const v = (s ?? '').trim()
  if (!v) return { kind: 'none', value: '' }
  const m = v.match(/^@(every|daily|weekdays)\s+(\S+)$/)
  if (m) return { kind: m[1] as SchedKind, value: m[2] }
  return { kind: 'custom', value: v }
}
export function formatSchedule(kind: SchedKind, value: string): string {
  if (kind === 'none') return ''
  if (kind === 'custom') return value
  return `@${kind} ${value}`
}
export function describeSchedule(s: string | undefined): string {
  const { kind, value } = parseSchedule(s)
  if (kind === 'none') return '不定时'
  if (kind === 'every') return `每 ${value.replace(/m$/, ' 分钟').replace(/h$/, ' 小时').replace(/s$/, ' 秒')}`
  if (kind === 'daily') return `每天 ${value}`
  if (kind === 'weekdays') return `工作日 ${value}`
  return value
}
