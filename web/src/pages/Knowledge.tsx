import { useEffect, useState } from 'react'
import { api, atLeast, fmtTime, type Doc, type Hit } from '../api'
import { useSession } from '../session'

export default function KnowledgePage() {
  const canEdit = atLeast(useSession().role, 'member')
  const [docs, setDocs] = useState<Doc[]>([])
  const [query, setQuery] = useState('VPN 密码输错几次会锁定？')
  const [mode, setMode] = useState('hybrid')
  const [hits, setHits] = useState<Hit[] | null>(null)
  const [took, setTook] = useState(0)
  const [title, setTitle] = useState('')
  const [text, setText] = useState('')
  const [msg, setMsg] = useState('')

  const load = () => api.get<{ documents: Doc[] }>('/api/kb/docs').then((r) => setDocs(r.documents ?? []))
  useEffect(() => {
    load()
  }, [])

  const search = async () => {
    try {
      const r = await api.post<{ hits: Hit[]; durationMs: number }>('/api/kb/search', { query, topK: 5, mode })
      setHits(r.hits ?? [])
      setTook(r.durationMs)
    } catch (e) {
      setMsg((e as Error).message)
    }
  }

  const addText = async () => {
    if (!title.trim() || !text.trim()) return
    try {
      await api.post('/api/kb/docs', { title, source: title.endsWith('.md') ? title : `${title}.md`, text })
      setTitle('')
      setText('')
      setMsg('已导入')
      load()
    } catch (e) {
      setMsg((e as Error).message)
    }
  }

  const upload = async (files: FileList | null) => {
    if (!files?.length) return
    try {
      for (const f of Array.from(files)) {
        const form = new FormData()
        form.append('file', f)
        await api.upload('/api/kb/upload', form)
      }
      setMsg(`已上传 ${files.length} 个文件`)
      load()
    } catch (e) {
      setMsg((e as Error).message)
    }
  }

  const remove = async (d: Doc) => {
    if (!confirm(`删除《${d.title}》？`)) return
    try {
      await api.del(`/api/kb/docs/${d.id}`)
      load()
    } catch (e) {
      setMsg((e as Error).message)
    }
  }

  return (
    <div className="page">
      <header className="page-head">
        <div>
          <h2>知识库（RAG）</h2>
          <p className="muted">Markdown 按标题层级切块，向量检索 + BM25 关键词检索用 RRF 融合，回答时带编号引用。</p>
        </div>
      </header>

      <section className="card">
        <h3>检索测试</h3>
        <div className="row">
          <input className="grow" value={query} onChange={(e) => setQuery(e.target.value)} onKeyDown={(e) => e.key === 'Enter' && search()} />
          <select value={mode} onChange={(e) => setMode(e.target.value)}>
            <option value="hybrid">混合检索（RRF）</option>
            <option value="vector">仅向量</option>
            <option value="keyword">仅关键词（BM25）</option>
          </select>
          <button className="primary" onClick={search}>检索</button>
        </div>
        {msg && !canEdit && <div className="error">{msg}</div>}
        {hits && <p className="muted small">耗时 {took} ms</p>}
        {hits && (
          <table>
            <thead>
              <tr><th>#</th><th>文档 / 小节</th><th>相关度</th><th>向量</th><th>关键词</th><th>内容</th></tr>
            </thead>
            <tbody>
              {hits.map((h) => (
                <tr key={h.n}>
                  <td>{h.n}</td>
                  <td>{h.title}<br /><small className="muted">{h.heading}</small></td>
                  <td>{h.score.toFixed(3)}</td>
                  <td>{h.vector.toFixed(3)}</td>
                  <td>{h.keyword.toFixed(2)}</td>
                  <td className="clip">{h.text}</td>
                </tr>
              ))}
              {hits.length === 0 && <tr><td colSpan={6} className="muted">没有结果</td></tr>}
            </tbody>
          </table>
        )}
      </section>

      <div className={canEdit ? 'grid2' : ''}>
        {canEdit && <section className="card">
          <h3>导入文档</h3>
          <label className="file">
            上传 .md / .txt 文件
            <input type="file" multiple accept=".md,.txt,.markdown" onChange={(e) => upload(e.target.files)} />
          </label>
          <p className="muted small">或直接粘贴文本：</p>
          <input placeholder="标题，例如：会议室预订规则" value={title} onChange={(e) => setTitle(e.target.value)} />
          <textarea rows={6} placeholder="# 标题&#10;## 小节&#10;正文……" value={text} onChange={(e) => setText(e.target.value)} />
          <div className="row end">
            {msg && <span className="muted">{msg}</span>}
            <button className="primary" onClick={addText}>导入</button>
          </div>
        </section>}

        <section className="card">
          <h3>文档列表（{docs.length}）</h3>
          <table>
            <thead>
              <tr><th>标题</th><th>来源</th><th>块数</th><th>导入时间</th><th></th></tr>
            </thead>
            <tbody>
              {docs.map((d) => (
                <tr key={d.id}>
                  <td>{d.title}</td>
                  <td><small>{d.source}</small></td>
                  <td>{d.chunks}</td>
                  <td><small>{fmtTime(d.createdAt)}</small></td>
                  <td>{canEdit && <button className="link danger" onClick={() => remove(d)}>删除</button>}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </section>
      </div>
    </div>
  )
}
