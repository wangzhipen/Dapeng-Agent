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
import { Icon, Loading, useTheme, type IconName } from './ui'

interface PageDef {
  id: string
  name: string
  desc: string
  icon: IconName
  group: string
  min?: Role // 至少需要的空间角色
  super?: boolean // 只有平台管理员可见
}

const PAGES: PageDef[] = [
  { id: 'chat', name: '智能体对话', desc: '工具调用 · RAG 引用', icon: 'chat', group: '工作台' },
  { id: 'workflows', name: '工作流', desc: '编排 · 审批 · 定时', icon: 'flow', group: '工作台' },
  { id: 'kb', name: '知识库', desc: '导入 · 切分 · 检索', icon: 'book', group: '构建' },
  { id: 'prompts', name: '提示词', desc: '模板 · 版本管理', icon: 'prompt', group: '构建' },
  { id: 'frameworks', name: 'LangChain · LlamaIndex', desc: '框架智能体 · 检索器对比', icon: 'layers', group: '构建' },
  { id: 'eval', name: '评测调优', desc: '版本对比 · 检索评测', icon: 'eval', group: '运营' },
  { id: 'observe', name: '运行监控', desc: '链路追踪 · 指标', icon: 'activity', group: '运营' },
  { id: 'members', name: '成员', desc: '角色 · 通知 · 空间模型', icon: 'users', group: '管理' },
  { id: 'audit', name: '审计日志', desc: '谁在何时做了什么', min: 'admin', icon: 'audit', group: '管理' },
  { id: 'admin', name: '平台管理', desc: '用户 · 空间 · 模型 · 连接器', super: true, icon: 'settings', group: '管理' },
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

  if (state.kind === 'loading')
    return (
      <div className="auth-page">
        <div className="auth-card">
          <Loading lines={3} label="正在连接服务…" />
        </div>
      </div>
    )
  if (state.kind === 'error')
    return (
      <div className="auth-page">
        <div className="auth-card">
          <h3>无法连接服务</h3>
          <div className="error">{state.message}</div>
          <p className="muted small">请确认服务已启动、网络可达，然后重试。</p>
          <button className="primary" onClick={loadMe}>
            <Icon name="refresh" />
            重试
          </button>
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
  const [drawer, setDrawer] = useState(false)
  const [collapsed, setCollapsed] = useState(() => {
    try {
      return localStorage.getItem('dapeng-sidebar-collapsed') === '1'
    } catch {
      return false
    }
  })
  const [theme, setTheme] = useTheme()
  const toggleSidebar = () =>
    setCollapsed((v) => {
      const next = !v
      try {
        localStorage.setItem('dapeng-sidebar-collapsed', next ? '1' : '0')
      } catch {
        // ignore
      }
      return next
    })

  // 当前空间：上次选的空间还在就用它，否则用服务端给的默认空间
  const workspace = useMemo(() => {
    const saved = getWorkspace()
    return me.workspaces.find((w) => w.id === saved) ?? me.workspaces.find((w) => w.id === me.defaultWorkspace) ?? me.workspaces[0]
  }, [me])
  useEffect(() => {
    if (workspace && workspace.id !== getWorkspace()) setWorkspace(workspace.id)
  }, [workspace])

  useEffect(() => {
    const onHash = () => {
      setPage(currentPage())
      setDrawer(false)
    }
    window.addEventListener('hashchange', onHash)
    return () => window.removeEventListener('hashchange', onHash)
  }, [])

  useEffect(() => {
    if (workspace) api.get<Info>('/api/info').then(setInfo).catch(() => {})
  }, [workspace])

  const session: Session | null = workspace ? { me, workspace, role: workspace.role, reload } : null
  const visible = PAGES.filter(
    (p) =>
      (p.super ? me.user.superAdmin : !p.min || atLeast(workspace?.role, p.min)) &&
      // agent-py 没部署时不显示框架页面，免得点进去只看到连接失败；直接打开链接时仍然可以看到原因
      (p.id !== 'frameworks' || info?.frameworks !== false || page === 'frameworks'),
  )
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

  const groups = visible.reduce<{ name: string; pages: PageDef[] }[]>((acc, p) => {
    const g = acc.find((x) => x.name === p.group)
    if (g) g.pages.push(p)
    else acc.push({ name: p.group, pages: [p] })
    return acc
  }, [])
  const current = active === 'account' ? '账号设置' : (visible.find((p) => p.id === active)?.name ?? '')
  const dark = theme === 'dark' || (theme === 'system' && matchMedia('(prefers-color-scheme: dark)').matches)

  return (
    <SessionContext.Provider value={session}>
      <div className={`layout ${drawer ? 'drawer-open' : ''} ${collapsed ? 'sidebar-collapsed' : ''}`}>
        <header className="topbar">
          <button className="ghost" aria-label="打开导航" onClick={() => setDrawer(true)}>
            <Icon name="menu" size={20} />
          </button>
          <div className="topbar-title">
            <span className="logo">鹏</span>
            {current}
          </div>
          <button className="ghost" aria-label="切换深浅色" onClick={() => setTheme(dark ? 'light' : 'dark')}>
            <Icon name={dark ? 'sun' : 'moon'} size={18} />
          </button>
        </header>
        <div className="drawer-mask" onClick={() => setDrawer(false)} />
        <aside className="sidebar">
          <div className="brand">
            <div className="logo">鹏</div>
            <div className="grow brand-text">
              <div className="brand-name">Dapeng Agent</div>
              <div className="brand-sub">企业智能体平台</div>
            </div>
            <button className="ghost sidebar-collapse" onClick={toggleSidebar} title={collapsed ? '展开侧栏' : '收起侧栏'} aria-label={collapsed ? '展开侧栏' : '收起侧栏'}>
              <Icon name="panelLeft" size={16} />
            </button>
          </div>
          <label className="ws-switch" title="切换工作空间">
            <select
              aria-label="工作空间"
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
          <nav aria-label="主导航">
            {groups.map((g) => (
              <div key={g.name}>
                <div className="nav-label">{g.name}</div>
                {g.pages.map((p) => (
                  <a key={p.id} href={`#/${p.id}`} className={active === p.id ? 'active' : ''} title={`${p.name} · ${p.desc}`} onClick={() => setDrawer(false)}>
                    <Icon name={p.icon} size={16} />
                    <span>{p.name}</span>
                    <small>{p.desc}</small>
                  </a>
                ))}
              </div>
            ))}
          </nav>
          {info && (
            <div className="sidebar-info">
              <div className="sidebar-model" title={info.model}>
                <span className="dot" />
                <b>{info.model.replace(/^openai:/, '')}</b>
              </div>
              <div className="sidebar-meta">
                知识库 {String(info.kb.documents ?? 0)} 篇 · {info.storage === 'postgres' ? 'PG' : '文件'} · {String(info.kb.embedder)}
              </div>
              {info.mock && <div className="sidebar-warn">演示模式：{me.user.superAdmin ? '请至平台管理配置模型' : '请联系管理员配置模型'}</div>}
              {info.embedFallback ? (
                <div className="sidebar-warn" title="保存的向量模型调用失败，已临时改用本地哈希向量。到 平台管理 → 模型 查看原因。">向量模型不可用，已切哈希向量</div>
              ) : info.reindexing ? (
                <div className="sidebar-warn">正在重建知识库索引…</div>
              ) : info.kb.embedder === 'local-hash' && !info.mock ? (
                <div className="sidebar-warn" title="local-hash 是演示用的哈希向量，到 平台管理 → 模型 配置向量模型后自动重建索引。">未配置向量模型，检索受限</div>
              ) : null}
            </div>
          )}
          <div className="user-box">
            <a href="#/account" className={active === 'account' ? 'active' : ''} onClick={() => setDrawer(false)}>
              <span className="avatar">{(me.user.name || '?').slice(0, 1).toUpperCase()}</span>
              <span className="user-meta">
                <b>{me.user.name}</b>
                <small>{me.user.superAdmin ? '平台管理员' : roleName[session.role]} · 账号设置</small>
              </span>
            </a>
            <div className="user-actions">
              <button className="ghost" title={dark ? '切换到浅色' : '切换到深色'} aria-label="切换深浅色" onClick={() => setTheme(dark ? 'light' : 'dark')}>
                <Icon name={dark ? 'sun' : 'moon'} />
              </button>
              <button className="ghost" title="退出登录" aria-label="退出登录" onClick={logout}>
                <Icon name="logout" />
              </button>
            </div>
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
