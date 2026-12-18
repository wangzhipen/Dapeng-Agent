import { useEffect, useState } from 'react'
import { api, ApiError, fmtTime } from '../api'
import { chatHints, providerNames, providerOrder } from './Settings'

interface WSModel {
  custom: boolean
  provider?: string
  baseUrl?: string
  model?: string
  apiKeyHint?: string
  updatedAt?: string
  updatedBy?: string
  running: string
  platform: string
  providers: Record<string, string>
}

// WorkspaceModelCard 让空间管理员给本空间单独配置对话模型（例如财务空间用私有部署的模型）。
// 向量模型和知识库索引是平台统一的，不在这里配。
export default function WorkspaceModelCard() {
  const [v, setV] = useState<WSModel | null>(null)
  const [edit, setEdit] = useState(false)
  const [provider, setProvider] = useState('deepseek')
  const [baseUrl, setBaseUrl] = useState('')
  const [model, setModel] = useState('')
  const [apiKey, setApiKey] = useState('')
  const [busy, setBusy] = useState('')
  const [err, setErr] = useState('')
  const [msg, setMsg] = useState('')

  const apply = (x: WSModel) => {
    setV(x)
    if (x.custom) {
      setProvider(x.provider ?? 'custom')
      setBaseUrl(x.baseUrl ?? '')
      setModel(x.model ?? '')
    }
    setApiKey('')
  }
  useEffect(() => {
    api.get<WSModel>('/api/workspace/model').then(apply, (e: ApiError) => setErr(e.message))
  }, [])

  const act = async (name: string, fn: () => Promise<WSModel>, ok: string) => {
    setBusy(name)
    setErr('')
    setMsg('')
    try {
      apply(await fn())
      setEdit(false)
      setMsg(ok)
    } catch (e) {
      setErr((e as ApiError).message)
    } finally {
      setBusy('')
    }
  }
  const save = () =>
    act('save', () => api.put<WSModel>('/api/workspace/model', { provider, baseUrl, model, ...(apiKey ? { apiKey } : {}) }), '已保存，本空间的对话和工作流已改用这个模型')
  const reset = () => {
    if (!confirm('删除本空间的模型配置，改回跟随平台？')) return
    act('reset', () => api.del<WSModel>('/api/workspace/model'), '已改回跟随平台')
  }

  if (!v) return err ? <section className="card"><p className="error">{err}</p></section> : null
  const isMock = provider === 'mock'
  const keepKey = v.custom && v.provider === provider && !!v.apiKeyHint

  return (
    <section className="card form">
      <div className="row between">
        <div>
          <h3>本空间的对话模型</h3>
          <p className="muted small">
            默认跟随平台（<code>{v.platform}</code>）。可以给本空间单独接一个模型，例如敏感部门用私有部署的模型；只影响本空间的对话、工作流和评测。
            向量模型和知识库索引由平台统一配置。
          </p>
        </div>
        <span className={v.custom ? 'chip ok' : 'chip'}>{v.custom ? '单独配置' : '跟随平台'}</span>
      </div>
      <p>
        正在使用 <code>{v.running}</code>
        {v.custom && v.updatedBy && <small className="muted">　{v.updatedBy} 于 {fmtTime(v.updatedAt)} 修改</small>}
      </p>
      {msg && <p className="notice">{msg}</p>}
      {err && <p className="error">{err}</p>}
      {!edit ? (
        <div className="row gap">
          <button onClick={() => setEdit(true)}>{v.custom ? '修改' : '单独配置'}</button>
          {v.custom && <button className="ghost" onClick={reset} disabled={!!busy}>{busy === 'reset' ? '处理中…' : '改回跟随平台'}</button>}
        </div>
      ) : (
        <>
          <label className="field">
            模型服务
            <select value={provider} onChange={(e) => { setProvider(e.target.value); setModel(chatHints[e.target.value]?.[0] ?? ''); setBaseUrl('') }}>
              {providerOrder.map((p) => <option key={p} value={p}>{providerNames[p]}</option>)}
            </select>
          </label>
          {!isMock && (
            <>
              <label className="field">
                接口地址
                <input value={baseUrl} placeholder={v.providers[provider] || 'https://…/v1'} onChange={(e) => setBaseUrl(e.target.value)} />
              </label>
              <label className="field">
                对话模型
                <input list="ws-chat-models" value={model} placeholder="模型名称" onChange={(e) => setModel(e.target.value)} />
                <datalist id="ws-chat-models">{(chatHints[provider] ?? []).map((m) => <option key={m} value={m} />)}</datalist>
              </label>
              <label className="field">
                API Key
                <input type="password" autoComplete="off" value={apiKey} placeholder={keepKey ? `${v.apiKeyHint}，不改就留空` : 'sk-…'} onChange={(e) => setApiKey(e.target.value)} />
              </label>
            </>
          )}
          <p className="muted small">保存前会先调用一次模型，调不通不会保存。API Key 加密保存，页面上只显示尾号。</p>
          <div className="row gap">
            <button className="primary" onClick={save} disabled={!!busy}>{busy === 'save' ? '检查并保存中…' : '保存'}</button>
            <button className="ghost" onClick={() => setEdit(false)}>取消</button>
          </div>
        </>
      )}
    </section>
  )
}
