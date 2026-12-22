import { useEffect, useState } from 'react'
import { api, ApiError, fmtTime, roleName, type AdminUser, type AdminWorkspace, type Role } from '../api'
import { useSession } from '../session'
import { AuditLog } from './Audit'
import { ConnectorsPanel, ModelSettingsPanel } from './Settings'
import { OpsPanel } from './admin/Ops'
import { Icon, Loading } from '../ui'

type Tab = 'users' | 'workspaces' | 'model' | 'connectors' | 'ops' | 'audit'

export default function AdminPage() {
  const [tab, setTab] = useState<Tab>('users')
  return (
    <div className="page">
      <header className="page-head">
        <div className="page-title">
          <span className="page-icon"><Icon name="settings" size={18} /></span>
          <div>
            <h2>平台管理</h2>
            <p className="muted">管理账号、工作空间、模型接入、业务系统连接器和运维（备份、数据保留、限流）。每个工作空间的知识库、提示词版本、运行记录和审计日志相互隔离。</p>
          </div>
        </div>
      </header>
      <div className="tabs">
          <button className={tab === 'users' ? 'active' : ''} onClick={() => setTab('users')}>用户</button>
          <button className={tab === 'workspaces' ? 'active' : ''} onClick={() => setTab('workspaces')}>工作空间</button>
          <button className={tab === 'model' ? 'active' : ''} onClick={() => setTab('model')}>模型</button>
          <button className={tab === 'connectors' ? 'active' : ''} onClick={() => setTab('connectors')}>连接器</button>
          <button className={tab === 'ops' ? 'active' : ''} onClick={() => setTab('ops')}>运维</button>
          <button className={tab === 'audit' ? 'active' : ''} onClick={() => setTab('audit')}>平台审计</button>
      </div>
      {tab === 'users' && <Users />}
      {tab === 'workspaces' && <Workspaces />}
      {tab === 'model' && <ModelSettingsPanel />}
      {tab === 'connectors' && <ConnectorsPanel />}
      {tab === 'ops' && <OpsPanel />}
      {tab === 'audit' && <AuditLog path="/api/admin/audit" />}
    </div>
  )
}

function useFeedback() {
  const [err, setErr] = useState('')
  const [msg, setMsg] = useState('')
  const run = async (fn: () => Promise<unknown>, ok: string) => {
    setErr('')
    setMsg('')
    try {
      await fn()
      setMsg(ok)
      return true
    } catch (e) {
      setErr((e as ApiError).message)
      return false
    }
  }
  const view = (
    <>
      {err && <div className="error">{err}</div>}
      {msg && <div className="notice">{msg}</div>}
    </>
  )
  return { run, view }
}

function Users() {
  const { me } = useSession()
  const [users, setUsers] = useState<AdminUser[] | null>(null)
  const [workspaces, setWorkspaces] = useState<AdminWorkspace[]>([])
  const [form, setForm] = useState({ email: '', name: '', password: '', superAdmin: false, workspace: '', role: 'member' as Role })
  const { run, view } = useFeedback()

  const load = () => {
    api.get<AdminUser[]>('/api/admin/users').then(setUsers)
    api.get<AdminWorkspace[]>('/api/admin/workspaces').then(setWorkspaces)
  }
  useEffect(load, [])

  const create = async () => {
    const ok = await run(() => api.post('/api/admin/users', form), `已创建 ${form.email}，请把初始密码告诉对方，首次登录后需要修改`)
    if (ok) {
      setForm({ ...form, email: '', name: '', password: '' })
      load()
    }
  }
  const patch = async (u: AdminUser, body: object, ok: string) => {
    if (await run(() => api.patch(`/api/admin/users/${u.id}`, body), ok)) load()
  }
  const resetPassword = (u: AdminUser) => {
    const pw = prompt(`给 ${u.email} 设置一个临时密码（至少 8 位，包含字母和数字）。对方登录后需要修改，原有登录会全部失效。`)
    if (pw) patch(u, { password: pw }, `已重置 ${u.email} 的密码`)
  }
  const remove = async (u: AdminUser) => {
    if (!confirm(`删除账号 ${u.email}？会同时移出所有空间并删除其 API Key，不能恢复。`)) return
    if (await run(() => api.del(`/api/admin/users/${u.id}`), `已删除 ${u.email}`)) load()
  }

  return (
    <>
      <section className="card">
        <h3>创建用户</h3>
        <div className="row">
          <input className="grow" type="email" placeholder="登录邮箱" value={form.email} onChange={(e) => setForm({ ...form, email: e.target.value })} />
          <input placeholder="姓名（可选）" value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} />
          <input type="text" autoComplete="off" placeholder="初始密码" value={form.password} onChange={(e) => setForm({ ...form, password: e.target.value })} />
        </div>
        <div className="row">
          <select value={form.workspace} onChange={(e) => setForm({ ...form, workspace: e.target.value })}>
            <option value="">暂不加入空间</option>
            {workspaces.map((w) => (
              <option key={w.id} value={w.id}>加入：{w.name}</option>
            ))}
          </select>
          {form.workspace && (
            <select value={form.role} onChange={(e) => setForm({ ...form, role: e.target.value as Role })}>
              <option value="viewer">只读</option>
              <option value="member">成员</option>
              <option value="admin">管理员</option>
            </select>
          )}
          <label className="check">
            <input type="checkbox" checked={form.superAdmin} onChange={(e) => setForm({ ...form, superAdmin: e.target.checked })} />
            平台管理员
          </label>
          <div className="grow" />
          <button className="primary" onClick={create}>创建</button>
        </div>
      </section>
      {view}
      <section className="card">
        <h3>全部用户{users ? `（${users.length}）` : ''}</h3>
        {users === null ? (
          <Loading />
        ) : (
          <div className="table-wrap">
            <table>
              <thead>
                <tr><th>姓名</th><th>邮箱</th><th>所在空间</th><th>最近登录</th><th>状态</th><th></th></tr>
              </thead>
              <tbody>
                {users.map((u) => (
                  <tr key={u.id}>
                    <td className="nowrap">
                      {u.name}
                      {u.superAdmin && <span className="chip mid">平台管理员</span>}
                    </td>
                    <td><small>{u.email}</small></td>
                    <td>
                      <small>{u.superAdmin ? '全部空间' : u.workspaces?.length ? u.workspaces.map((w) => `${w.name}（${roleName[w.role]}）`).join('、') : <span className="muted">未加入</span>}</small>
                    </td>
                    <td className="nowrap"><small>{fmtTime(u.lastLoginAt)}</small></td>
                    <td className="nowrap">
                      {u.disabled ? <span className="chip bad">已停用</span> : u.mustChangePassword ? <span className="chip">待改初始密码</span> : <span className="chip ok">正常</span>}
                    </td>
                    <td className="actions">
                      {u.id !== me.user.id && (
                        <>
                          <button className="link" onClick={() => patch(u, { disabled: !u.disabled }, `${u.disabled ? '已启用' : '已停用'} ${u.email}`)}>{u.disabled ? '启用' : '停用'}</button>
                          <button className="link" onClick={() => patch(u, { superAdmin: !u.superAdmin }, `已更新 ${u.email}`)}>{u.superAdmin ? '取消平台管理员' : '设为平台管理员'}</button>
                          <button className="link" onClick={() => resetPassword(u)}>重置密码</button>
                          <button className="link danger" onClick={() => remove(u)}>删除</button>
                        </>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>
    </>
  )
}

function Workspaces() {
  const { reload } = useSession()
  const [list, setList] = useState<AdminWorkspace[] | null>(null)
  const [name, setName] = useState('')
  const [desc, setDesc] = useState('')
  const { run, view } = useFeedback()

  const load = () => api.get<AdminWorkspace[]>('/api/admin/workspaces').then(setList)
  useEffect(() => {
    load()
  }, [])

  const create = async () => {
    if (!name.trim()) return
    if (await run(() => api.post('/api/admin/workspaces', { name: name.trim(), description: desc.trim() }), `已创建「${name.trim()}」，你是它的管理员`)) {
      setName('')
      setDesc('')
      load()
      reload()
    }
  }
  const rename = async (w: AdminWorkspace) => {
    const n = prompt('新的空间名称', w.name)
    if (n && (await run(() => api.patch(`/api/admin/workspaces/${w.id}`, { name: n, description: w.description ?? '' }), '已改名'))) {
      load()
      reload()
    }
  }
  const remove = async (w: AdminWorkspace) => {
    const typed = prompt(`删除「${w.name}」会同时删除它的知识库、提示词版本、运行记录和审计日志，不能恢复。\n请输入空间名称确认：`)
    if (typed === null) return
    if (typed !== w.name) {
      alert('名称不一致，没有删除')
      return
    }
    if (await run(() => api.del(`/api/admin/workspaces/${w.id}`), `已删除「${w.name}」`)) {
      load()
      reload()
    }
  }

  return (
    <>
      <section className="card">
        <h3>新建工作空间</h3>
        <div className="row">
          <input placeholder="名称，例如：财务部" value={name} onChange={(e) => setName(e.target.value)} />
          <input className="grow" placeholder="说明（可选）" value={desc} onChange={(e) => setDesc(e.target.value)} />
          <button className="primary" onClick={create}>创建</button>
        </div>
      </section>
      {view}
      <section className="card">
        <h3>全部空间{list ? `（${list.length}）` : ''}</h3>
        {list === null ? (
          <Loading />
        ) : (
          <div className="table-wrap">
            <table>
              <thead>
                <tr><th>名称</th><th>说明</th><th>成员数</th><th>创建时间</th><th></th></tr>
              </thead>
              <tbody>
                {list.map((w) => (
                  <tr key={w.id}>
                    <td className="nowrap">{w.name}</td>
                    <td><small>{w.description}</small></td>
                    <td className="nowrap">{w.members}</td>
                    <td className="nowrap"><small>{fmtTime(w.createdAt)}</small></td>
                    <td className="actions">
                      <button className="link" onClick={() => rename(w)}>改名</button>
                      {w.id !== 'default' && <button className="link danger" onClick={() => remove(w)}>删除</button>}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>
    </>
  )
}
