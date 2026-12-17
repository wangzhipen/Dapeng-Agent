// 编辑器表单里用到的小组件：变量插入、键值对、JSON 文本框。
import { useEffect, useRef, useState, type ReactNode } from 'react'
import { Icon } from '../../ui'

/** 一个带说明的表单项。 */
export function Field({ label, hint, children }: { label: string; hint?: ReactNode; children: ReactNode }) {
  return (
    <label className="wf-field">
      <span className="wf-field-label">{label}</span>
      {children}
      {hint && <small className="muted">{hint}</small>}
    </label>
  )
}

/** 文本框 + 可以点选插入的变量引用。 */
export function TextRef({
  value,
  onChange,
  refs,
  multiline,
  placeholder,
  mono,
  rows = 3,
  readOnly,
  label,
}: {
  value: string
  onChange: (v: string) => void
  refs: string[]
  multiline?: boolean
  placeholder?: string
  mono?: boolean
  rows?: number
  readOnly?: boolean
  label?: string
}) {
  const ref = useRef<HTMLInputElement & HTMLTextAreaElement>(null)
  const [open, setOpen] = useState(false)
  const insert = (r: string) => {
    const el = ref.current
    const token = `{{${r}}}`
    if (!el) return onChange(value + token)
    const a = el.selectionStart ?? value.length
    const b = el.selectionEnd ?? value.length
    onChange(value.slice(0, a) + token + value.slice(b))
    setOpen(false)
    requestAnimationFrame(() => {
      el.focus()
      el.setSelectionRange(a + token.length, a + token.length)
    })
  }
  const common = {
    ref,
    value,
    placeholder,
    readOnly,
    'aria-label': label,
    className: mono ? 'mono' : undefined,
    onChange: (e: { target: { value: string } }) => onChange(e.target.value),
  }
  return (
    <div className="wf-textref">
      {multiline ? <textarea rows={rows} spellCheck={false} {...common} /> : <input {...common} />}
      {!readOnly && refs.length > 0 && (
        <div className="wf-refs">
          <button type="button" className="link small" onClick={() => setOpen(!open)} aria-expanded={open}>
            <Icon name="plus" size={12} /> 插入变量
          </button>
          {open && (
            <div className="wf-refs-list">
              {refs.map((r) => (
                <button type="button" key={r} className="chip" onClick={() => insert(r)}>
                  {r}
                </button>
              ))}
            </div>
          )}
        </div>
      )}
    </div>
  )
}

/** 键值对编辑。 */
export function KVEditor({
  value,
  onChange,
  keyHint = '名称',
  valueHint = '值',
  readOnly,
}: {
  value: Record<string, string>
  onChange: (v: Record<string, string>) => void
  keyHint?: string
  valueHint?: string
  readOnly?: boolean
}) {
  // 用行列表编辑，避免改键名时顺序乱跳
  const [rows, setRows] = useState(() => Object.entries(value))
  const last = useRef(JSON.stringify(value))
  useEffect(() => {
    const s = JSON.stringify(value)
    if (s !== last.current) {
      last.current = s
      setRows(Object.entries(value))
    }
  }, [value])
  const commit = (next: [string, string][]) => {
    setRows(next)
    const obj = Object.fromEntries(next.filter(([k]) => k.trim() !== ''))
    last.current = JSON.stringify(obj)
    onChange(obj)
  }
  return (
    <div className="wf-kv">
      {rows.map(([k, v], i) => (
        <div className="wf-kv-row" key={i}>
          <input value={k} placeholder={keyHint} aria-label={keyHint} readOnly={readOnly} onChange={(e) => commit(rows.map((r, j) => (j === i ? [e.target.value, r[1]] : r)))} />
          <input value={v} placeholder={valueHint} aria-label={valueHint} readOnly={readOnly} onChange={(e) => commit(rows.map((r, j) => (j === i ? [r[0], e.target.value] : r)))} />
          {!readOnly && (
            <button type="button" className="icon-btn" aria-label="删除这一行" onClick={() => commit(rows.filter((_, j) => j !== i))}>
              <Icon name="trash" size={14} />
            </button>
          )}
        </div>
      ))}
      {!readOnly && (
        <button type="button" className="link small" onClick={() => setRows([...rows, ['', '']])}>
          <Icon name="plus" size={12} /> 添加一行
        </button>
      )}
    </div>
  )
}

/** JSON 文本框：输入合法时才回写，否则显示错误。 */
export function JSONField({
  value,
  onChange,
  rows = 4,
  readOnly,
  label,
  allowText,
}: {
  value: unknown
  onChange: (v: unknown) => void
  rows?: number
  readOnly?: boolean
  label?: string
  allowText?: boolean
}) {
  const show = (v: unknown) => (v === undefined ? '' : typeof v === 'string' && allowText ? v : JSON.stringify(v, null, 2))
  const [text, setText] = useState(() => show(value))
  const [err, setErr] = useState('')
  const last = useRef(value)
  useEffect(() => {
    if (value !== last.current) {
      last.current = value
      setText(show(value))
      setErr('')
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [value])
  return (
    <>
      <textarea
        className="mono"
        rows={rows}
        spellCheck={false}
        value={text}
        readOnly={readOnly}
        aria-label={label}
        onChange={(e) => {
          const t = e.target.value
          setText(t)
          if (t.trim() === '') {
            setErr('')
            last.current = undefined
            return onChange(undefined)
          }
          try {
            const v = JSON.parse(t)
            setErr('')
            last.current = v
            onChange(v)
          } catch {
            if (allowText) {
              setErr('')
              last.current = t
              onChange(t)
            } else setErr('不是合法的 JSON')
          }
        }}
      />
      {err && <small className="error">{err}</small>}
    </>
  )
}

export function show(v: unknown): string {
  if (v === undefined || v === null) return ''
  return typeof v === 'string' ? v : JSON.stringify(v, null, 2)
}
