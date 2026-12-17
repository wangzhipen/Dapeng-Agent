import { useCallback, useEffect, useMemo, useState } from 'react'
import { api, atLeast, getWorkspace, roleName, setWorkspace, type Info, type Me, type Role } from './api'
import { SessionContext, type Session } from './session'
import ChatPage from './pages/Chat'
import KnowledgePage from './pages/Knowledge'
import PromptsPage from './pages/Prompts'
import WorkflowsPage from './pages/Workflows'
import EvalPage from './pages/Eval'
import FrameworksPage from './pages/Frameworks'
import ObservePage from './pages/Observe'
import MembersPage from './pages/Members'
import AuditPage from './pages/Audit'
import AccountPage from './pages/Account'
import AdminPage from './pages/Admin'
import { ChangePasswordForm, LoginPage } from './pages/Login'
import { ErrorBoundary } from './ErrorBoundary'

interface PageDef {
  id: string
  name: string
  desc: string
  min?: Role // 至少需要的空间角色
  super?: boolean // 只有平台管理员可见
}

const PAGES: PageDef[] = [
  { id: 'chat', name: '智能体对话', desc: '工具调用 · RAG 引用' },
  { id: 'kb', name: '知识库', desc: '导入 · 切分 · 检索' },
  { id: 'prompts', name: '提示词', desc: '模板 · 版本管理' },
  { id: 'workflows', name: '工作流', desc: '编排 · 审批 · 定时' },
  { id: 'eval', name: '评测调优', desc: '版本对比 · 检索评测' },
  { id: 'frameworks', name: 'LangChain · LlamaIndex', desc: '框架智能体 · 检索器对比' },
  { id: 'observe', name: '运行监控', desc: '链路追踪 · 指标' },
  { id: 'members', name: '成员', desc: '角色 · 权限' },
  { id: 'audit', name: '审计日志', desc: '谁在何时做了什么', min: 'admin' },
  { id: 'admin', name: '平台管理', desc: '用户 · 空间 · 模型 · 连接器', super: true },
]

function currentPage(): string {
  return location.hash.replace('#/', '') || 'chat'
}

type State = { kind: 'loading' } | { kind: 'login' } | { kind: 'error'; message: string } | { kind: 'ready'; me: Me }

export default function App() {
  const [state, setState] = useState<State>({ kind: 'loading' })
  const [mustChange, setMustChange] = useState(false)

  const loadMe = useCallback(() => {
    api
      .get<Me>('/api/me')
      .then((me) => {
        setMustChange(me.user.mustChangePassword && me.via === 'session')
        setState({ kind: 'ready', me })
      })
      .catch((e) => (e.status === 401 ? setState({ kind: 'login' }) : setState({ kind: 'error', message: e.message })))
  }, [])

  useEffect(() => {
    loadMe()
    const onUnauthorized = () => setState({ kind: 'login' })
    const onMustChange = () => setMustChange(true)
    window.addEventListener('dapeng-unauthorized', onUnauthorized)
    window.addEventListener('dapeng-must-change-password', onMustChange)
    return () => {
      window.removeEventListener('dapeng-unauthorized', onUnauthorized)
      window.removeEventListener('dapeng-must-change-password', onMustChange)
    }
  }, [loadMe])

  if (state.kind === 'loading') return <div className="auth-page muted">加载中…</div>
  if (state.kind === 'error')
    return (
      <div className="auth-page">
        <div className="auth-card">
          <h3>无法连接服务</h3>
          <div className="error">{state.message}</div>
          <button onClick={loadMe}>重试</button>
        </div>
      </div>
    )
  if (state.kind === 'login')
    return (
      <LoginPage
        onDone={(me) => {
          setMustChange(me.user.mustChangePassword)
          setState({ kind: 'ready', me })
        }}
      />
    )
  if (mustChange)
    return (
      <div className="auth-page">
        <div className="auth-card">
          <h3>修改初始密码</h3>
          <ChangePasswordForm forced onDone={loadMe} />
          <button className="link" onClick={logout}>退出登录</button>
        </div>
      </div>
    )
  return <Shell me={state.me} reload={loadMe} />
}

async function logout() {
  try {
    await api.post('/api/auth/logout')
  } finally {
    location.hash = ''
    location.reload()
  }
}

function Shell({ me, reload }: { me: Me; reload: () => void }) {
  const [page, setPage] = useState(currentPage())
  const [info, setInfo] = useState<Info | null>(null)

  // 当前空间：上次选的空间还在就用它，否则用服务端给的默认空间
  const workspace = useMemo(() => {
    const saved = getWorkspace()
    return me.workspaces.find((w) => w.id === saved) ?? me.workspaces.find((w) => w.id === me.defaultWorkspace) ?? me.workspaces[0]
  }, [me])
  useEffect(() => {
    if (workspace && workspace.id !== getWorkspace()) setWorkspace(workspace.id)
  }, [workspace])

  useEffect(() => {
    const onHash = () => setPage(currentPage())
    window.addEventListener('hashchange', onHash)
    return () => window.removeEventListener('hashchange', onHash)
  }, [])

  useEffect(() => {
    if (workspace) api.get<Info>('/api/info').then(setInfo).catch(() => {})
  }, [workspace])

  const session: Session | null = workspace ? { me, workspace, role: workspace.role, reload } : null
  const visible = PAGES.filter((p) => (p.super ? me.user.superAdmin : !p.min || atLeast(workspace?.role, p.min)))
  const active = page === 'account' || visible.some((p) => p.id === page) ? page : 'chat'

  if (!session) {
    return (
      <div className="auth-page">
        <div className="auth-card">
          <h3>还没有加入任何工作空间</h3>
          <p className="muted">请联系管理员把你加入一个工作空间。</p>
          <button onClick={reload}>刷新</button>
          <button className="link" onClick={logout}>退出登录</button>
        </div>
      </div>
    )
  }

  return (
    <SessionContext.Provider value={session}>
      <div className="layout">
        <aside className="sidebar">
          <div className="brand">
            <div className="logo">鹏</div>
            <div>
              <div className="brand-name">Dapeng Agent</div>
              <div className="brand-sub">企业智能体平台</div>
            </div>
          </div>
          <label className="ws-switch">
            <small>工作空间</small>
            <select
              value={session.workspace.id}
              onChange={(e) => {
                setWorkspace(e.target.value)
                location.reload() // 切换空间后所有页面重新加载数据
              }}
            >
              {me.workspaces.map((w) => (
                <option key={w.id} value={w.id}>
                  {w.name}（{roleName[w.role]}）
                </option>
              ))}
            </select>
          </label>
          <nav>
            {visible.map((p) => (
              <a key={p.id} href={`#/${p.id}`} className={active === p.id ? 'active' : ''}>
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
              {info.mock && <div className="badge warn">演示模式（未配置模型）{me.user.superAdmin ? '：到 平台管理 → 模型 里配置' : '，请联系平台管理员配置'}</div>}
              <div>
                知识库：{String(info.kb.documents ?? 0)} 篇 / {String(info.kb.chunks ?? 0)} 块
              </div>
              <div>
                存储：{info.storage === 'postgres' ? 'PostgreSQL' : '本地文件'} · {String(info.kb.embedder)}
              </div>
            </div>
          )}
          <div className="user-box">
            <a href="#/account" className={active === 'account' ? 'active' : ''}>
              <b>{me.user.name}</b>
              <small>
                {me.user.superAdmin ? '平台管理员' : roleName[session.role]} · 账号设置
              </small>
            </a>
            <button className="link" onClick={logout}>
              退出
            </button>
          </div>
        </aside>
        <main className="main">
          <ErrorBoundary key={active} area={active}>
            {active === 'chat' && <ChatPage />}
            {active === 'kb' && <KnowledgePage />}
            {active === 'prompts' && <PromptsPage />}
            {active === 'workflows' && <WorkflowsPage />}
            {active === 'eval' && <EvalPage />}
            {active === 'frameworks' && <FrameworksPage />}
            {active === 'observe' && <ObservePage />}
            {active === 'members' && <MembersPage />}
            {active === 'audit' && <AuditPage />}
            {active === 'admin' && <AdminPage />}
            {active === 'account' && <AccountPage />}
          </ErrorBoundary>
        </main>
      </div>
    </SessionContext.Provider>
  )
}
