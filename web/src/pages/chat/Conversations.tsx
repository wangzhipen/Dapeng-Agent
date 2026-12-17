import { useEffect, useState } from 'react'
import { api, download, relTime, type Conversation } from '../../api'

// 左侧的历史对话列表：搜索、置顶、改名、导出、删除。
export function ConversationList(props: {
  current: string
  refresh: number
  onOpen: (c: Conversation) => void
  onNew: () => void
  onDeleted: (id: string) => void
}) {
  const [list, setList] = useState<Conversation[]>([])
  const [q, setQ] = useState('')
  const [err, setErr] = useState('')
  const [open, setOpen] = useState(false) // 手机上折叠

  const load = (query = q) =>
    api
      .get<Conversation[]>(`/api/conversations${query ? `?q=${encodeURIComponent(query)}` : ''}`)
      .then((l) => {
        setList(l)
        setErr('')
      })
      .catch((e) => setErr(e.message))

  useEffect(() => {
    load()
  }, [props.refresh])
  useEffect(() => {
    const t = setTimeout(() => load(q), 250)
    return () => clearTimeout(t)
  }, [q])

  const act = async (fn: () => Promise<unknown>) => {
    try {
      await fn()
      await load()
    } catch (e) {
      setErr((e as Error).message)
    }
  }
  const rename = (c: Conversation) => {
    const t = prompt('对话标题', c.title)
    if (t && t.trim() && t !== c.title) act(() => api.put(`/api/conversations/${c.id}`, { title: t.trim() }))
  }
  const remove = (c: Conversation) => {
    if (!confirm(`删除对话「${c.title}」？删除后不能恢复。`)) return
    act(async () => {
      await api.del(`/api/conversations/${c.id}`)
      props.onDeleted(c.id)
    })
  }

  const current = list.find((c) => c.id === props.current)
  return (
    <aside className={`conv-list ${open ? 'open' : ''}`}>
      <div className="conv-head">
        <button className="primary" onClick={() => { props.onNew(); setOpen(false) }}>＋ 新对话</button>
        <button className="conv-toggle" onClick={() => setOpen(!open)} aria-expanded={open}>
          {open ? '收起' : `历史对话${current ? `：${current.title}` : ''}`}
        </button>
      </div>
      <div className="conv-body">
        <input className="conv-search" placeholder="搜索标题或内容" value={q} onChange={(e) => setQ(e.target.value)} />
        {err && <p className="error small">{err}</p>}
        {list.length === 0 && <p className="muted small">{q ? '没有匹配的对话' : '还没有对话记录。提问后会自动保存在这里，只有你自己能看到。'}</p>}
        <ul>
          {list.map((c) => (
            <li key={c.id} className={c.id === props.current ? 'active' : ''}>
              <button className="conv-item" onClick={() => { props.onOpen(c); setOpen(false) }} title={c.preview}>
                <span className="conv-title">{c.pinned && <span className="pin">置顶</span>}{c.title}</span>
                <small>{relTime(c.updatedAt)} · {c.count} 条</small>
              </button>
              <details className="conv-menu">
                <summary aria-label="更多操作">⋯</summary>
                <div>
                  <button className="link" onClick={() => rename(c)}>改名</button>
                  <button className="link" onClick={() => act(() => api.put(`/api/conversations/${c.id}`, { pinned: !c.pinned }))}>{c.pinned ? '取消置顶' : '置顶'}</button>
                  <button className="link" onClick={() => act(() => download(`/api/conversations/${c.id}/export`, `${c.title}.md`))}>导出 Markdown</button>
                  <button className="link danger" onClick={() => remove(c)}>删除</button>
                </div>
              </details>
            </li>
          ))}
        </ul>
      </div>
    </aside>
  )
}
