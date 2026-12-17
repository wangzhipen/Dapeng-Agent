// 工作流画布：拖动节点、从节点下方的圆点拉线连接、拖动空白处平移、按钮或 Ctrl+滚轮缩放。
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type PointerEvent as RPointerEvent } from 'react'
import type { WorkflowDef } from '../../api'
import { Icon } from '../../ui'
import { edgesOf, meta, NODE_H, NODE_W, START, startPos, type Edge } from './model'

export type Selection = { kind: 'node'; id: string } | { kind: 'edge'; edge: Edge } | null

interface Props {
  def: WorkflowDef
  selected: Selection
  status: Record<string, string>
  current?: string
  readOnly: boolean
  onSelect: (s: Selection) => void
  onMove: (id: string, x: number, y: number, done: boolean) => void
  onConnect: (from: string, to: string, kind: Edge['kind']) => void
  onDropType: (type: string, x: number, y: number) => void
  onLayout: () => void
}

const STATUS_TEXT: Record<string, string> = {
  succeeded: '成功',
  failed: '失败',
  waiting_approval: '待审批',
  rejected: '已驳回',
  skipped: '跳过',
  running: '运行中',
}

type Drag =
  | { mode: 'pan'; sx: number; sy: number; px: number; py: number }
  | { mode: 'node'; id: string; sx: number; sy: number; ox: number; oy: number; moved: boolean }
  | { mode: 'link'; from: string; kind: Edge['kind']; x: number; y: number }

export default function Canvas(p: Props) {
  const wrap = useRef<HTMLDivElement>(null)
  const [pan, setPan] = useState({ x: 0, y: 0 })
  const [zoom, setZoom] = useState(1)
  const [drag, setDrag] = useState<Drag | null>(null)
  const fitted = useRef('')

  const nodes = p.def.steps
  const edges = useMemo(() => edgesOf(p.def), [p.def])
  const start = startPos(p.def)
  const pos = useCallback(
    (id: string) => (id === START ? start : nodes.find((s) => s.id === id)?.position ?? { x: 0, y: 0 }),
    [nodes, start],
  )

  const fit = useCallback(() => {
    const el = wrap.current
    if (!el) return
    const pts = [start, ...nodes.map((s) => s.position ?? { x: 0, y: 0 })]
    const minX = Math.min(...pts.map((q) => q.x)) - 40
    const minY = Math.min(...pts.map((q) => q.y)) - 40
    const maxX = Math.max(...pts.map((q) => q.x)) + NODE_W + 40
    const maxY = Math.max(...pts.map((q) => q.y)) + NODE_H + 40
    const z = Math.min(1.1, Math.max(0.35, Math.min(el.clientWidth / (maxX - minX), el.clientHeight / (maxY - minY))))
    setZoom(z)
    setPan({ x: (el.clientWidth - (maxX - minX) * z) / 2 - minX * z, y: Math.max(8, (el.clientHeight - (maxY - minY) * z) / 2) - minY * z })
  }, [nodes, start])

  // 换了流程时自动适配一次
  useLayoutEffect(() => {
    if (fitted.current === p.def.id) return
    fitted.current = p.def.id
    fit()
  }, [p.def.id, fit])

  const toCanvas = (cx: number, cy: number) => {
    const r = wrap.current!.getBoundingClientRect()
    return { x: (cx - r.left - pan.x) / zoom, y: (cy - r.top - pan.y) / zoom }
  }

  const zoomAt = (factor: number, cx?: number, cy?: number) => {
    const el = wrap.current
    if (!el) return
    const r = el.getBoundingClientRect()
    const ax = cx ?? r.left + r.width / 2
    const ay = cy ?? r.top + r.height / 2
    const z = Math.min(2, Math.max(0.3, zoom * factor))
    const k = z / zoom
    setPan({ x: ax - r.left - (ax - r.left - pan.x) * k, y: ay - r.top - (ay - r.top - pan.y) * k })
    setZoom(z)
  }

  useEffect(() => {
    const el = wrap.current
    if (!el) return
    const onWheel = (e: WheelEvent) => {
      e.preventDefault()
      if (e.ctrlKey || e.metaKey) zoomAt(e.deltaY < 0 ? 1.1 : 1 / 1.1, e.clientX, e.clientY)
      else setPan((q) => ({ x: q.x - e.deltaX, y: q.y - e.deltaY }))
    }
    el.addEventListener('wheel', onWheel, { passive: false })
    return () => el.removeEventListener('wheel', onWheel)
  })

  const down = (e: RPointerEvent, d: Drag) => {
    if (e.button !== 0) return
    e.stopPropagation()
    ;(e.target as Element).setPointerCapture?.(e.pointerId)
    setDrag(d)
  }

  const move = (e: RPointerEvent) => {
    if (!drag) return
    if (drag.mode === 'pan') setPan({ x: drag.px + e.clientX - drag.sx, y: drag.py + e.clientY - drag.sy })
    else if (drag.mode === 'node') {
      const dx = (e.clientX - drag.sx) / zoom
      const dy = (e.clientY - drag.sy) / zoom
      if (!drag.moved && Math.hypot(dx, dy) < 4) return
      if (!drag.moved) setDrag({ ...drag, moved: true })
      p.onMove(drag.id, Math.round(drag.ox + dx), Math.round(drag.oy + dy), false)
    } else {
      const q = toCanvas(e.clientX, e.clientY)
      setDrag({ ...drag, x: q.x, y: q.y })
    }
  }

  const up = (e: RPointerEvent) => {
    if (!drag) return
    if (drag.mode === 'pan') {
      if (Math.hypot(e.clientX - drag.sx, e.clientY - drag.sy) < 4) p.onSelect(null)
    } else if (drag.mode === 'node') {
      if (drag.moved) {
        const s = nodes.find((n) => n.id === drag.id)
        if (s?.position) p.onMove(drag.id, s.position.x, s.position.y, true)
      } else p.onSelect(drag.id === START ? null : { kind: 'node', id: drag.id })
    } else {
      const el = document.elementFromPoint(e.clientX, e.clientY)?.closest('[data-node]') as HTMLElement | null
      const to = el?.dataset.node
      if (to && to !== START && to !== drag.from) p.onConnect(drag.from, to, drag.kind)
    }
    setDrag(null)
  }

  const path = (a: { x: number; y: number }, b: { x: number; y: number }) => {
    const dy = Math.max(40, Math.abs(b.y - a.y) / 2)
    if (b.y < a.y + 20) {
      // 往回连：从侧面绕
      const side = Math.max(a.x, b.x) + NODE_W / 2 + 40
      return `M ${a.x} ${a.y} C ${a.x} ${a.y + 60}, ${side} ${a.y + 60}, ${side} ${(a.y + b.y) / 2} S ${b.x} ${b.y - 60}, ${b.x} ${b.y}`
    }
    return `M ${a.x} ${a.y} C ${a.x} ${a.y + dy}, ${b.x} ${b.y - dy}, ${b.x} ${b.y}`
  }
  const outPoint = (id: string, kind: Edge['kind']) => {
    const q = pos(id)
    const h = id === START ? 44 : NODE_H
    const dx = kind === 'then' ? NODE_W * 0.3 : kind === 'else' ? NODE_W * 0.7 : NODE_W / 2
    return { x: q.x + dx, y: q.y + h }
  }
  const inPoint = (id: string) => {
    const q = pos(id)
    return { x: q.x + NODE_W / 2, y: q.y }
  }

  const sameEdge = (a: Edge, b: Edge) => a.from === b.from && a.to === b.to && a.kind === b.kind
  const handle = (id: string, kind: Edge['kind'], label?: string) =>
    !p.readOnly && (
      <span
        className={`wf-handle ${kind}`}
        title={label ? `拖到另一个节点：${label}` : '拖到另一个节点来连接'}
        onPointerDown={(e) => {
          const q = outPoint(id, kind)
          down(e, { mode: 'link', from: id, kind, x: q.x, y: q.y })
        }}
      >
        {label && <small>{label}</small>}
      </span>
    )

  return (
    <div
      ref={wrap}
      className={`wf-canvas ${drag?.mode === 'pan' ? 'panning' : ''}`}
      onPointerDown={(e) => down(e, { mode: 'pan', sx: e.clientX, sy: e.clientY, px: pan.x, py: pan.y })}
      onPointerMove={move}
      onPointerUp={up}
      onPointerCancel={() => setDrag(null)}
      onDragOver={(e) => {
        if (!p.readOnly && e.dataTransfer.types.includes('application/x-wf-node')) e.preventDefault()
      }}
      onDrop={(e) => {
        const t = e.dataTransfer.getData('application/x-wf-node')
        if (!t || p.readOnly) return
        e.preventDefault()
        const q = toCanvas(e.clientX, e.clientY)
        p.onDropType(t, Math.round(q.x - NODE_W / 2), Math.round(q.y - NODE_H / 2))
      }}
      role="application"
      aria-label="工作流画布"
    >
      <div className="wf-world" style={{ transform: `translate(${pan.x}px, ${pan.y}px) scale(${zoom})` }}>
        <svg className="wf-edges" width="1" height="1" aria-hidden="true">
          <defs>
            <marker id="wf-arrow" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse">
              <path d="M 0 0 L 10 5 L 0 10 z" className="wf-arrow" />
            </marker>
          </defs>
          {edges.map((e) => {
            const a = outPoint(e.from, e.kind)
            const b = inPoint(e.to)
            const d = path(a, b)
            const sel = p.selected?.kind === 'edge' && sameEdge(p.selected.edge, e)
            const done = p.status[e.from] === 'succeeded' && !!p.status[e.to]
            return (
              <g key={`${e.from}-${e.kind}-${e.to}`} className={`wf-edge ${e.kind} ${sel ? 'selected' : ''} ${done ? 'done' : ''}`}>
                <path d={d} className="wf-edge-line" markerEnd="url(#wf-arrow)" />
                {e.from !== START && (
                  <path
                    d={d}
                    className="wf-edge-hit"
                    onPointerDown={(ev) => {
                      ev.stopPropagation()
                      p.onSelect({ kind: 'edge', edge: e })
                    }}
                  />
                )}
                {e.kind !== 'next' && (
                  <text x={a.x + (e.kind === 'then' ? -14 : 6)} y={a.y + 18} className="wf-edge-label">
                    {e.kind === 'then' ? '是' : '否'}
                  </text>
                )}
              </g>
            )
          })}
          {drag?.mode === 'link' && <path d={path(outPoint(drag.from, drag.kind), { x: drag.x, y: drag.y })} className="wf-edge-line pending" />}
        </svg>

        <div
          className="wf-node start"
          data-node={START}
          style={{ left: start.x, top: start.y, width: NODE_W }}
          onPointerDown={(e) => e.stopPropagation()}
        >
          <span className="wf-node-icon tone-green">
            <Icon name="play" size={14} />
          </span>
          <div className="wf-node-text">
            <b>开始</b>
            <small>{p.def.inputs?.length ? `输入：${p.def.inputs.map((i) => i.name).join('、')}` : '没有输入参数'}</small>
          </div>
          {handle(START, 'next')}
        </div>

        {nodes.map((s) => {
          const m = meta(s.type)
          const st = p.status[s.id]
          const sel = p.selected?.kind === 'node' && p.selected.id === s.id
          const q = s.position ?? { x: 0, y: 0 }
          const running = p.current === s.id && !st
          return (
            <div
              key={s.id}
              data-node={s.id}
              className={`wf-node ${sel ? 'selected' : ''} ${st ?? ''} ${running ? 'running' : ''}`}
              style={{ left: q.x, top: q.y, width: NODE_W }}
              onPointerDown={(e) => down(e, { mode: 'node', id: s.id, sx: e.clientX, sy: e.clientY, ox: q.x, oy: q.y, moved: false })}
              onKeyDown={(e) => {
                if (e.key === 'Enter' || e.key === ' ') p.onSelect({ kind: 'node', id: s.id })
              }}
              tabIndex={0}
              role="button"
              aria-label={`${m.label}：${s.name || s.id}`}
              aria-pressed={sel}
            >
              <span className={`wf-node-icon tone-${m.tone}`}>
                <Icon name={m.icon} size={14} />
              </span>
              <div className="wf-node-text">
                <b>{s.name || s.id}</b>
                <small>
                  {m.label}
                  {s.type === 'tool' && s.tool ? ` · ${s.tool}` : ''}
                  {s.type === 'http' && s.url ? ` · ${(s.method || 'GET').toUpperCase()}` : ''}
                  {s.type === 'loop' && s.do ? ` · ${meta(s.do.type).label}` : ''}
                </small>
              </div>
              {(st || running) && <span className={`wf-node-badge ${st ?? 'running'}`}>{STATUS_TEXT[st ?? 'running'] ?? st}</span>}
              {s.type !== 'start' && <span className="wf-in" />}
              {s.type === 'condition' ? (
                <>
                  {handle(s.id, 'then', '是')}
                  {handle(s.id, 'else', '否')}
                </>
              ) : s.type !== 'end' ? (
                handle(s.id, 'next')
              ) : null}
            </div>
          )
        })}
      </div>

      {nodes.length === 0 && (
        <div className="wf-canvas-empty">
          <Icon name="flow" size={22} />
          <div>从左边选一个节点开始搭建流程</div>
          <small className="muted">点一下添加到最后，或者拖到画布上的任意位置</small>
        </div>
      )}

      <div className="wf-zoom" onPointerDown={(e) => e.stopPropagation()}>
        <button className="icon-btn" title="缩小" aria-label="缩小" onClick={() => zoomAt(1 / 1.2)}>−</button>
        <span className="muted small">{Math.round(zoom * 100)}%</span>
        <button className="icon-btn" title="放大" aria-label="放大" onClick={() => zoomAt(1.2)}>+</button>
        <button className="icon-btn" title="适合窗口" aria-label="适合窗口" onClick={fit}>
          <Icon name="eye" size={14} />
        </button>
        {!p.readOnly && (
          <button className="icon-btn" title="自动排版" aria-label="自动排版" onClick={() => { p.onLayout(); setTimeout(fit, 0) }}>
            <Icon name="layers" size={14} />
          </button>
        )}
      </div>
    </div>
  )
}
