// 通用界面组件：加载、空状态、出错、页头、提示消息和主题。
import { createContext, useCallback, useContext, useEffect, useRef, useState, type ReactNode } from 'react'
import { Icon, type IconName } from './Icon'

export { Icon }
export type { IconName }

/** 页面标题区：图标 + 标题 + 一句说明，右侧放操作。 */
export function PageHeader({ icon, title, desc, actions }: { icon?: IconName; title: string; desc?: ReactNode; actions?: ReactNode }) {
  return (
    <div className="page-head">
      <div className="page-title">
        {icon && (
          <span className="page-icon">
            <Icon name={icon} size={18} />
          </span>
        )}
        <div>
          <h2>{title}</h2>
          {desc && <p className="muted">{desc}</p>}
        </div>
      </div>
      {actions && <div className="row page-actions">{actions}</div>}
    </div>
  )
}

/** 加载中的骨架屏。lines 是灰条数量。 */
export function Loading({ lines = 3, label }: { lines?: number; label?: string }) {
  return (
    <div className="loading" role="status" aria-live="polite">
      {label && <div className="muted small">{label}</div>}
      {Array.from({ length: lines }, (_, i) => (
        <div key={i} className="skeleton" style={{ width: `${92 - ((i * 17) % 40)}%` }} />
      ))}
    </div>
  )
}

export function Spinner({ size = 14 }: { size?: number }) {
  return <span className="spinner" style={{ width: size, height: size }} aria-hidden="true" />
}

/** 空状态：说明为什么是空的，以及下一步可以做什么。 */
export function Empty({ icon = 'inbox', title, desc, action }: { icon?: IconName; title: string; desc?: ReactNode; action?: ReactNode }) {
  return (
    <div className="empty-state">
      <span className="empty-icon">
        <Icon name={icon} size={22} />
      </span>
      <div className="empty-title">{title}</div>
      {desc && <div className="muted small">{desc}</div>}
      {action && <div className="empty-action">{action}</div>}
    </div>
  )
}

/** 出错状态：错误原因 + 重试按钮。 */
export function ErrorState({ error, retry }: { error: unknown; retry?: () => void }) {
  const msg = error instanceof Error ? error.message : String(error ?? '未知错误')
  return (
    <div className="error-state" role="alert">
      <Icon name="alert" size={18} />
      <div className="grow">
        <div className="error-title">加载失败</div>
        <div className="small">{msg}</div>
      </div>
      {retry && (
        <button onClick={retry}>
          <Icon name="refresh" /> 重试
        </button>
      )}
    </div>
  )
}

/** 统一的数据加载：返回数据、错误、是否加载中和重新加载。 */
export function useLoad<T>(fn: () => Promise<T>, deps: unknown[] = []) {
  const [data, setData] = useState<T | undefined>(undefined)
  const [error, setError] = useState<unknown>(null)
  const [loading, setLoading] = useState(true)
  const seq = useRef(0)
  const reload = useCallback(() => {
    const n = ++seq.current
    setLoading(true)
    setError(null)
    return fn()
      .then((d) => {
        if (n === seq.current) setData(d)
      })
      .catch((e) => {
        if (n === seq.current) setError(e)
      })
      .finally(() => {
        if (n === seq.current) setLoading(false)
      })
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, deps)
  useEffect(() => {
    reload()
  }, [reload])
  return { data, error, loading, reload, setData }
}

/** 加载、出错、空三种状态的统一外壳。 */
export function Async<T>({
  state,
  empty,
  lines,
  children,
}: {
  state: { data: T | undefined; error: unknown; loading: boolean; reload: () => void }
  empty?: (d: T) => ReactNode | null
  lines?: number
  children: (d: T) => ReactNode
}) {
  if (state.error) return <ErrorState error={state.error} retry={state.reload} />
  if (state.data === undefined) return <Loading lines={lines} />
  const e = empty?.(state.data)
  if (e) return <>{e}</>
  return <>{children(state.data)}</>
}

// ---------- 提示消息 ----------

type ToastKind = 'ok' | 'error' | 'info'
interface ToastItem {
  id: number
  kind: ToastKind
  text: string
}
const ToastCtx = createContext<(text: string, kind?: ToastKind) => void>(() => {})

export function ToastProvider({ children }: { children: ReactNode }) {
  const [items, setItems] = useState<ToastItem[]>([])
  const push = useCallback((text: string, kind: ToastKind = 'ok') => {
    const id = Date.now() + Math.random()
    setItems((xs) => [...xs.slice(-3), { id, kind, text }])
    setTimeout(() => setItems((xs) => xs.filter((x) => x.id !== id)), kind === 'error' ? 6000 : 3000)
  }, [])
  return (
    <ToastCtx.Provider value={push}>
      {children}
      <div className="toasts" aria-live="polite">
        {items.map((t) => (
          <div key={t.id} className={`toast ${t.kind}`}>
            <Icon name={t.kind === 'ok' ? 'check' : t.kind === 'error' ? 'alert' : 'info'} />
            <span>{t.text}</span>
          </div>
        ))}
      </div>
    </ToastCtx.Provider>
  )
}

export function useToast() {
  return useContext(ToastCtx)
}

// ---------- 深浅色 ----------

export type Theme = 'light' | 'dark' | 'system'
const THEME_KEY = 'dapeng-theme'

export function getTheme(): Theme {
  const t = localStorage.getItem(THEME_KEY)
  return t === 'light' || t === 'dark' ? t : 'system'
}

export function applyTheme(t: Theme) {
  const dark = t === 'dark' || (t === 'system' && window.matchMedia?.('(prefers-color-scheme: dark)').matches)
  document.documentElement.dataset.theme = dark ? 'dark' : 'light'
}

export function useTheme(): [Theme, (t: Theme) => void] {
  const [theme, setTheme] = useState<Theme>(getTheme)
  useEffect(() => {
    applyTheme(theme)
    if (theme === 'system') localStorage.removeItem(THEME_KEY)
    else localStorage.setItem(THEME_KEY, theme)
    const mq = window.matchMedia?.('(prefers-color-scheme: dark)')
    const on = () => theme === 'system' && applyTheme('system')
    mq?.addEventListener?.('change', on)
    return () => mq?.removeEventListener?.('change', on)
  }, [theme])
  return [theme, setTheme]
}
