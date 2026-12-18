import { useEffect, useState } from 'react'
import { api, ApiError, type Me } from '../api'

export function LoginPage({ onDone }: { onDone: (me: Me) => void }) {
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  // 单点登录失败时服务端带着原因跳回来（?sso_error=…）
  const [err, setErr] = useState(() => new URLSearchParams(window.location.search).get('sso_error') ?? '')
  const [busy, setBusy] = useState(false)
  const [sso, setSso] = useState<{ name: string; url: string } | null>(null)

  useEffect(() => {
    api.get<{ oidc?: { name: string; url: string } }>('/api/auth/options').then((o) => setSso(o.oidc ?? null), () => {})
    if (new URLSearchParams(window.location.search).has('sso_error')) {
      window.history.replaceState(null, '', window.location.pathname + window.location.hash)
    }
  }, [])

  const submit = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!email.trim() || !password) {
      setErr('请填写邮箱和密码')
      return
    }
    setBusy(true)
    setErr('')
    try {
      onDone(await api.post<Me>('/api/auth/login', { email: email.trim(), password }))
    } catch (e) {
      setErr((e as ApiError).message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="auth-page">
      <form className="auth-card" onSubmit={submit}>
        <div className="brand">
          <div className="logo">鹏</div>
          <div>
            <div className="brand-name">Dapeng Agent</div>
            <div className="brand-sub">企业智能体平台</div>
          </div>
        </div>
        <h3>登录</h3>
        {sso && (
          <>
            <a className="button primary sso-btn" href={sso.url}>使用{sso.name}登录</a>
            <div className="auth-divider"><span>或用平台账号密码</span></div>
          </>
        )}
        <label className="field">
          邮箱
          <input type="email" autoComplete="username" autoFocus value={email} onChange={(e) => setEmail(e.target.value)} />
        </label>
        <label className="field">
          密码
          <input type="password" autoComplete="current-password" value={password} onChange={(e) => setPassword(e.target.value)} />
        </label>
        {err && <div className="error">{err}</div>}
        <button className={sso ? '' : 'primary'} type="submit" disabled={busy}>
          {busy ? '登录中…' : '登录'}
        </button>
        <p className="muted small">忘记密码请联系平台管理员重置。</p>
      </form>
    </div>
  )
}

// 修改密码表单：首次登录强制修改，也用于账号设置页。
export function ChangePasswordForm({ onDone, forced }: { onDone: () => void; forced?: boolean }) {
  const [oldPassword, setOld] = useState('')
  const [newPassword, setNew] = useState('')
  const [again, setAgain] = useState('')
  const [msg, setMsg] = useState('')
  const [err, setErr] = useState('')

  const submit = async (e: React.FormEvent) => {
    e.preventDefault()
    setErr('')
    setMsg('')
    if (newPassword !== again) {
      setErr('两次输入的新密码不一致')
      return
    }
    try {
      await api.post('/api/me/password', { oldPassword, newPassword })
      setOld('')
      setNew('')
      setAgain('')
      setMsg('密码已修改')
      onDone()
    } catch (e) {
      setErr((e as ApiError).message)
    }
  }

  return (
    <form className="col" onSubmit={submit}>
      {forced && <p className="notice">这是管理员设置的初始密码，请先改成只有你知道的密码。</p>}
      <label className="field">
        当前密码
        <input type="password" autoComplete="current-password" value={oldPassword} onChange={(e) => setOld(e.target.value)} />
      </label>
      <label className="field">
        新密码（至少 8 位，包含字母和数字）
        <input type="password" autoComplete="new-password" value={newPassword} onChange={(e) => setNew(e.target.value)} />
      </label>
      <label className="field">
        再输一次新密码
        <input type="password" autoComplete="new-password" value={again} onChange={(e) => setAgain(e.target.value)} />
      </label>
      {err && <div className="error">{err}</div>}
      {msg && <div className="muted">{msg}</div>}
      <div className="row end">
        <button className="primary" type="submit">修改密码</button>
      </div>
    </form>
  )
}
