import { useEffect, useState } from 'react'
import { api, getToken, setToken, type Info } from './api'
import ChatPage from './pages/Chat'
import KnowledgePage from './pages/Knowledge'
import PromptsPage from './pages/Prompts'
import WorkflowsPage from './pages/Workflows'
import EvalPage from './pages/Eval'
import ObservePage from './pages/Observe'

const PAGES = [
  { id: 'chat', name: '智能体对话', desc: '工具调用 · RAG 引用' },
  { id: 'kb', name: '知识库', desc: '导入 · 切分 · 检索' },
  { id: 'prompts', name: '提示词', desc: '模板 · 版本管理' },
  { id: 'workflows', name: '工作流', desc: '编排 · 审批 · 定时' },
  { id: 'eval', name: '评测调优', desc: '版本对比 · 检索评测' },
  { id: 'observe', name: '运行监控', desc: '链路追踪 · 指标' },
] as const

type PageID = (typeof PAGES)[number]['id']

function currentPage(): PageID {
  const h = location.hash.replace('#/', '') as PageID
  return PAGES.some((p) => p.id === h) ? h : 'chat'
}

export default function App() {
  const [page, setPage] = useState<PageID>(currentPage())
  const [info, setInfo] = useState<Info | null>(null)
  const [needToken, setNeedToken] = useState(false)
  const [tokenInput, setTokenInput] = useState(getToken())

  useEffect(() => {
    const onHash = () => setPage(currentPage())
    const onUnauthorized = () => setNeedToken(true)
    window.addEventListener('hashchange', onHash)
    window.addEventListener('dapeng-unauthorized', onUnauthorized)
    return () => {
      window.removeEventListener('hashchange', onHash)
      window.removeEventListener('dapeng-unauthorized', onUnauthorized)
    }
  }, [])

  useEffect(() => {
    api.get<Info>('/api/info').then(setInfo).catch(() => {})
  }, [needToken])

  return (
    <div className="layout">
      <aside className="sidebar">
        <div className="brand">
          <div className="logo">鹏</div>
          <div>
            <div className="brand-name">Dapeng Agent</div>
            <div className="brand-sub">企业智能体平台</div>
          </div>
        </div>
        <nav>
          {PAGES.map((p) => (
            <a key={p.id} href={`#/${p.id}`} className={page === p.id ? 'active' : ''}>
              <span>{p.name}</span>
              <small>{p.desc}</small>
            </a>
          ))}
        </nav>
        {info && (
          <div className="sidebar-info">
            <div>
              模型：<b>{info.model}</b>
            </div>
            {info.mock && <div className="badge warn">演示模式（未配置模型密钥）</div>}
            <div>
              知识库：{String(info.kb.documents ?? 0)} 篇 / {String(info.kb.chunks ?? 0)} 块
            </div>
            <div>
              向量：{String(info.kb.store)} · {String(info.kb.embedder)}
            </div>
            <div>
              工具 {info.tools} 个 · 工作流 {info.workflows} 个
            </div>
          </div>
        )}
      </aside>
      <main className="main">
        {page === 'chat' && <ChatPage />}
        {page === 'kb' && <KnowledgePage />}
        {page === 'prompts' && <PromptsPage />}
        {page === 'workflows' && <WorkflowsPage />}
        {page === 'eval' && <EvalPage />}
        {page === 'observe' && <ObservePage />}
      </main>
      {needToken && (
        <div className="modal-mask">
          <div className="modal">
            <h3>需要访问令牌</h3>
            <p className="muted">服务端设置了 AUTH_TOKEN，请输入令牌（只保存在本浏览器）。</p>
            <input type="password" value={tokenInput} onChange={(e) => setTokenInput(e.target.value)} placeholder="AUTH_TOKEN" />
            <div className="row end">
              <button
                className="primary"
                onClick={() => {
                  setToken(tokenInput.trim())
                  setNeedToken(false)
                  location.reload()
                }}
              >
                保存
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  )
}
