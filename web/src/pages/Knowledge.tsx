import { useEffect, useState } from 'react'
import { accessLabel, api, atLeast, chunkLabel, fmtTime, type Doc, type DocChunk, type KBConfigView, type Profile } from '../api'

const splitTopics = (s: string) => [...new Set(s.split(/[\s,，、;；]+/).map((t) => t.trim().toLowerCase()).filter(Boolean))]
import { useSession } from '../session'
import AccessEditor from './knowledge/Access'
import TopicsEditor from './knowledge/Topics'
import ChunkPreviewPanel from './knowledge/ChunkPreview'
import ConfigPanel from './knowledge/Config'
import DebugPanel from './knowledge/Debug'
import { MODE_NAME, RERANK_NAME, errText } from './knowledge/shared'
import { Icon } from '../ui'

const TABS = [
  ['docs', '文档'],
  ['debug', '检索调试'],
  ['chunk', '切分预览'],
  ['config', '检索配置'],
] as const
type Tab = (typeof TABS)[number][0]

export default function KnowledgePage() {
  const role = useSession().role
  const canEdit = atLeast(role, 'member')
  const isAdmin = atLeast(role, 'admin')
  const [tab, setTab] = useState<Tab>('docs')
  const [docs, setDocs] = useState<Doc[]>([])
  const [cfg, setCfg] = useState<KBConfigView | null>(null)
  const [title, setTitle] = useState('')
  const [text, setText] = useState('')
  const [msg, setMsg] = useState('')
  const [uploads, setUploads] = useState<{ name: string; state: 'pending' | 'ok' | 'error'; detail?: string }[]>([])
  const [view, setView] = useState<{ doc: Doc; chunks: DocChunk[] } | null>(null)
  const [docQ, setDocQ] = useState('')
  const [editAccess, setEditAccess] = useState<Doc | null>(null)
  const [editTopics, setEditTopics] = useState<Doc | null>(null)
  // 导入时就限制可见范围，敏感文档不会有「先对所有人可见」的空档
  const [newAccess, setNewAccess] = useState<'' | 'member' | 'admin'>('')
  const [newTopics, setNewTopics] = useState('')
  const [agentTopics, setAgentTopics] = useState<string[]>([])
  const shownDocs = docQ.trim() ? docs.filter((d) => `${d.title}\n${d.source}`.toLowerCase().includes(docQ.trim().toLowerCase())) : docs

  const load = () => api.get<{ documents: Doc[] }>('/api/kb/docs').then((r) => setDocs(r.documents ?? []))
  const loadCfg = () => api.get<KBConfigView>('/api/kb/config').then(setCfg)
  useEffect(() => {
    load()
    loadCfg()
    api.get<Profile[]>('/api/agents').then((a) => setAgentTopics([...new Set(a.flatMap((p) => p.knowledge ?? []))]), () => {})
  }, [])

  const addText = async () => {
    if (!title.trim() || !text.trim()) return
    try {
      const d = await api.post<Doc>('/api/kb/docs', {
        title,
        source: title.endsWith('.md') ? title : `${title}.md`,
        text,
        ...(newAccess ? { access: { minRole: newAccess } } : {}),
        topics: splitTopics(newTopics),
      })
      setTitle('')
      setText('')
      setMsg(d.redacted ? `已导入，自动遮盖了 ${d.redacted} 处疑似密码/密钥` : '已导入')
      load()
    } catch (e) {
      setMsg(errText(e))
    }
  }

  // 逐个上传：一个文件失败不影响其他文件，最后列出每个文件的结果
  const upload = async (input: HTMLInputElement) => {
    const files = Array.from(input.files ?? [])
    if (!files.length) return
    setMsg('')
    setUploads(files.map((f) => ({ name: f.name, state: 'pending' })))
    let ok = 0
    for (const [i, f] of files.entries()) {
      const form = new FormData()
      form.append('file', f)
      if (newAccess) form.append('access', JSON.stringify({ minRole: newAccess }))
      if (newTopics.trim()) form.append('topics', splitTopics(newTopics).join(','))
      try {
        const d = await api.upload<Doc>('/api/kb/upload', form)
        ok++
        setUploads((u) => u.map((x, j) => (j === i ? { ...x, state: 'ok', detail: `${d.title} · ${d.chunks} 块${d.redacted ? ` · 自动遮盖 ${d.redacted} 处疑似密码/密钥` : ''}` } : x)))
      } catch (e) {
        setUploads((u) => u.map((x, j) => (j === i ? { ...x, state: 'error', detail: errText(e) } : x)))
      }
    }
    input.value = ''
    setMsg(`已导入 ${ok} / ${files.length} 个文件`)
    load()
  }

  const remove = async (d: Doc) => {
    if (!confirm(`删除《${d.title}》？`)) return
    try {
      await api.del(`/api/kb/docs/${d.id}`)
      load()
    } catch (e) {
      setMsg(errText(e))
    }
  }

  const showChunks = async (d: Doc) => {
    try {
      setView({ doc: d, chunks: await api.get<DocChunk[]>(`/api/kb/docs/${d.id}/chunks`) })
    } catch (e) {
      setMsg(errText(e))
    }
  }

  return (
    <div className="page">
      <header className="page-head">
        <div className="page-title">
          <span className="page-icon"><Icon name="book" size={18} /></span>
          <div>
            <h2>知识库（RAG）</h2>
            <p className="muted">
              {cfg ? (
                <>当前配置：切分 {chunkLabel(cfg.chunk)}，{MODE_NAME[cfg.mode] ?? cfg.mode}，{RERANK_NAME[cfg.rerank] ?? cfg.rerank}，取前 {cfg.topK} 条。回答时带编号引用。</>
              ) : '文档切块后用向量检索和 BM25 关键词检索召回，RRF 融合排序，可选重排，回答时带编号引用。'}
            </p>
          </div>
        </div>
      </header>

      <div className="tabs">
        {TABS.map(([k, name]) => (
          <button key={k} className={tab === k ? 'active' : ''} onClick={() => setTab(k)}>{name}</button>
        ))}
      </div>

      {tab === 'debug' && <DebugPanel cfg={cfg} />}
      {tab === 'chunk' && <ChunkPreviewPanel cfg={cfg} docs={docs} />}
      {tab === 'config' && <ConfigPanel cfg={cfg} canEdit={isAdmin} onSaved={() => { loadCfg(); load() }} />}

      {tab === 'docs' && (
        <div className={canEdit ? 'kb-docs-grid' : ''}>
          {canEdit && <section className="card">
            <h3>导入文档</h3>
            <label className="field-inline">
              导入后谁能看到
              <select value={newAccess} onChange={(e) => setNewAccess(e.target.value as '' | 'member' | 'admin')}>
                <option value="">所有人</option>
                <option value="member">成员及以上（只读成员看不到）</option>
                <option value="admin">仅管理员</option>
              </select>
            </label>
            <label className="field-inline" title="智能体配置了知识范围时，只检索分类在范围内的文档；不填则只有不限范围的智能体能检索到">
              分类
              <input value={newTopics} list="kb-topic-list" placeholder={agentTopics.length ? `例如 ${agentTopics.slice(0, 3).join('、')}` : '可不填'} onChange={(e) => setNewTopics(e.target.value)} />
              <datalist id="kb-topic-list">{agentTopics.map((t) => <option key={t} value={t} />)}</datalist>
            </label>
            <label className="file">
              上传文件（Word、PDF、Markdown、TXT、HTML，单个不超过 20 MB）
              <input type="file" multiple accept=".md,.markdown,.txt,.docx,.pdf,.html,.htm" onChange={(e) => upload(e.currentTarget)} />
            </label>
            {uploads.length > 0 && (
              <ul className="upload-list">
                {uploads.map((u, i) => (
                  <li key={i} className={u.state}>
                    <span>{u.state === 'pending' ? '⏳' : u.state === 'ok' ? '✓' : '✗'}</span>
                    <b>{u.name}</b>
                    <small>{u.state === 'pending' ? '解析中…' : u.detail}</small>
                  </li>
                ))}
              </ul>
            )}
            <p className="muted small">扫描件 PDF 需要先做文字识别；旧版 .doc 请先另存为 .docx。</p>
            <p className="muted small">文档里的密码、令牌、API Key、私钥等会在入库前自动遮盖，避免通过检索结果泄露。</p>
            <p className="muted small">或直接粘贴文本：</p>
            <input placeholder="标题，例如：会议室预订规则" value={title} onChange={(e) => setTitle(e.target.value)} />
            <textarea rows={6} placeholder="# 标题&#10;## 小节&#10;正文……" value={text} onChange={(e) => setText(e.target.value)} />
            <div className="row end">
              {msg && <span className="muted">{msg}</span>}
              <button className="primary" onClick={addText}>导入</button>
            </div>
          </section>}

          <section className="card">
            <div className="row between wrap">
              <h3>文档列表（{docQ.trim() ? `${shownDocs.length} / ${docs.length}` : docs.length}）</h3>
              {docs.length > 0 && (
                <label className="search">
                  <Icon name="search" size={15} />
                  <input value={docQ} onChange={(e) => setDocQ(e.target.value)} placeholder="按标题或来源筛选" aria-label="筛选文档" />
                </label>
              )}
            </div>
            {!canEdit && msg && <p className="error">{msg}</p>}
            {docQ.trim() && shownDocs.length === 0 && <p className="muted">没有标题或来源包含“{docQ.trim()}”的文档。</p>}
            <div className="table-wrap">
              <table>
                <thead>
                  <tr><th>标题</th><th>来源</th><th>分类</th><th>块数</th><th className="nowrap">导入时间</th><th></th></tr>
                </thead>
                <tbody>
                  {shownDocs.map((d) => (
                    <tr key={d.id}>
                      <td>
                        {d.title}
                        {d.access && (
                          <span className="chip mid access-chip" title={d.access.users?.length ? `另外允许：${d.access.users.join('、')}` : undefined}>
                            <Icon name="lock" size={11} /> {accessLabel(d.access)}
                          </span>
                        )}
                      </td>
                      <td className="source-cell"><small title={d.source}>{d.source}</small></td>
                      <td>
                        {(d.topics ?? []).map((t) => <span key={t} className="chip topic-chip">{t}</span>)}
                        {!d.topics?.length && <span className="muted small">-</span>}
                      </td>
                      <td className="nowrap"><button className="link" onClick={() => showChunks(d)}>{d.chunks}</button></td>
                      <td className="nowrap"><small>{fmtTime(d.createdAt)}</small></td>
                      <td className="actions">
                        {isAdmin && <button className="link" onClick={() => setEditTopics(d)}>分类</button>}
                        {isAdmin && <button className="link" onClick={() => setEditAccess(d)}>可见范围</button>}
                        {canEdit && <button className="link danger" onClick={() => remove(d)}>删除</button>}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </section>
        </div>
      )}

      {editAccess && <AccessEditor doc={editAccess} onClose={() => setEditAccess(null)} onSaved={load} />}
      {editTopics && <TopicsEditor doc={editTopics} onClose={() => setEditTopics(null)} onSaved={load} />}

      {view && (
        <div className="modal-mask" onClick={() => setView(null)}>
          <div className="modal wide" onClick={(e) => e.stopPropagation()}>
            <div className="row between">
              <h3 style={{ margin: 0 }}>{view.doc.title} · {view.chunks.length} 块</h3>
              <button onClick={() => setView(null)}>关闭</button>
            </div>
            <div className="pieces">
              {view.chunks.map((c) => (
                <div className="piece" key={c.id}>
                  <div className="piece-head">
                    <span>#{c.index + 1} {c.heading}</span>
                    <span>{[...c.text].length} 字</span>
                  </div>
                  <div className="piece-text">{c.text}</div>
                </div>
              ))}
            </div>
          </div>
        </div>
      )}
    </div>
  )
}
