import { useEffect, useState } from 'react'
import { api, fmtTime, type Experiment } from '../../api'
import { errText } from '../knowledge/shared'
import { KIND_NAME, MissTable, PromptChanges, PromptTable, RetrievalTable } from './results'

// HistoryPanel 是调优记录：每次评测自动存一条，可以回看当时的配置、分数和逐题结果。
export default function HistoryPanel({ canDelete }: { canDelete: boolean }) {
  const [kind, setKind] = useState('')
  const [list, setList] = useState<Experiment[]>([])
  const [open, setOpen] = useState<Experiment | null>(null)
  const [sel, setSel] = useState(0)
  const [err, setErr] = useState('')

  const load = () =>
    api.get<Experiment[]>(`/api/eval/experiments${kind ? `?kind=${kind}` : ''}`).then(setList, (e) => setErr(errText(e)))
  useEffect(() => {
    load()
  }, [kind])

  const show = async (id: string) => {
    try {
      const e = await api.get<Experiment>(`/api/eval/experiments/${id}`)
      setOpen(e)
      const rows = e.retrieval ?? e.chunking ?? []
      setSel(Math.max(0, rows.findIndex((r) => r.label === e.best)))
    } catch (e) {
      setErr(errText(e))
    }
  }

  const remove = async (id: string) => {
    if (!confirm('删除这条实验记录？')) return
    try {
      await api.del(`/api/eval/experiments/${id}`)
      if (open?.id === id) setOpen(null)
      load()
    } catch (e) {
      setErr(errText(e))
    }
  }

  const download = (e: Experiment) => {
    const blob = new Blob([e.markdown ?? ''], { type: 'text/markdown' })
    const a = document.createElement('a')
    a.href = URL.createObjectURL(blob)
    a.download = `${e.id}.md`
    a.click()
    URL.revokeObjectURL(a.href)
  }

  const rows = open ? open.retrieval ?? open.chunking ?? [] : []

  return (
    <>
      <section className="card">
        <div className="row between">
          <h3>实验记录</h3>
          <div className="tabs">
            {['', 'prompt', 'retrieval', 'chunking'].map((k) => (
              <button key={k} className={kind === k ? 'active' : ''} onClick={() => setKind(k)}>{k ? KIND_NAME[k] : '全部'}</button>
            ))}
          </div>
        </div>
        <p className="muted small">每次在控制台或命令行跑评测都会自动保存一条，最多保留最近 200 条。点一行查看当时的全部结果。</p>
        {err && <p className="error">{err}</p>}
        <div className="table-wrap">
          <table>
            <thead><tr><th>时间</th><th>类型</th><th>评测集</th><th>对比项</th><th>最好</th><th>说明</th><th>操作人</th><th></th></tr></thead>
            <tbody>
              {list.map((e) => (
                <tr key={e.id} className={open?.id === e.id ? 'selected' : ''} onClick={() => show(e.id)} style={{ cursor: 'pointer' }}>
                  <td className="small nowrap">{fmtTime(e.createdAt)}</td>
                  <td className="nowrap">{KIND_NAME[e.kind] ?? e.kind}</td>
                  <td className="nowrap">{e.set}</td>
                  <td className="small">{e.labels.join(' / ')}</td>
                  <td className="small nowrap">{e.best ? <><b>{e.best}</b> <span className="muted">{e.metric} {e.bestValue.toFixed(3)}</span></> : '-'}</td>
                  <td className="small">{e.note}</td>
                  <td className="small nowrap">{e.actor}</td>
                  <td className="actions">{canDelete && <button className="link danger" onClick={(ev) => { ev.stopPropagation(); remove(e.id) }}>删除</button>}</td>
                </tr>
              ))}
              {list.length === 0 && <tr><td colSpan={8} className="muted">还没有实验记录。去其它几个标签页跑一次评测。</td></tr>}
            </tbody>
          </table>
        </div>
      </section>

      {open && (
        <section className="card">
          <div className="row between">
            <h3>{KIND_NAME[open.kind]}实验 · {fmtTime(open.createdAt)}</h3>
            <div className="row">
              {open.markdown && <button onClick={() => download(open)}>下载 Markdown 报告</button>}
              <button onClick={() => setOpen(null)}>收起</button>
            </div>
          </div>
          <p className="muted small">
            评测集 {open.set} · 对话模型 {open.model}{open.embedder && <> · 向量模型 {open.embedder}</>} · {open.actor}
            {open.note && <> · {open.note}</>}
          </p>
          {open.prompts && (
            <>
              <PromptTable sums={open.prompts} />
              <PromptChanges key={open.id} sums={open.prompts} />
            </>
          )}
          {rows.length > 0 && (
            <>
              <RetrievalTable rows={rows} chunking={open.kind === 'chunking'} selected={sel} onSelect={setSel} />
              {rows[sel] && <MissTable key={open.id + sel} r={rows[sel]} />}
            </>
          )}
        </section>
      )}
    </>
  )
}
