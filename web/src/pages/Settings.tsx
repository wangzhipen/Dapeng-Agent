import { useEffect, useState } from 'react'
import {
  api,
  ApiError,
  fmtTime,
  type ConnectorCheck,
  type ConnectorsBody,
  type ConnectorStatus,
  type ModelCheck,
  type ModelSettings,
} from '../api'
import { Icon, Loading, ErrorState } from '../ui'

export const providerNames: Record<string, string> = {
  openai: 'OpenAI',
  deepseek: 'DeepSeek',
  dashscope: '通义千问（阿里云百炼）',
  moonshot: 'Kimi（Moonshot）',
  zhipu: '智谱 GLM',
  siliconflow: '硅基流动',
  ollama: 'Ollama（本地部署）',
  custom: '其他 OpenAI 兼容服务',
  mock: '演示模式（离线 Mock，不调用真实模型）',
}
export const providerOrder = ['openai', 'deepseek', 'dashscope', 'moonshot', 'zhipu', 'siliconflow', 'ollama', 'custom', 'mock']

// 常见模型名，只作输入提示，可以填任意名称
export const chatHints: Record<string, string[]> = {
  openai: ['gpt-4o-mini', 'gpt-4o', 'gpt-4.1-mini'],
  deepseek: ['deepseek-chat'],
  dashscope: ['qwen-plus', 'qwen-max', 'qwen-turbo'],
  moonshot: ['moonshot-v1-8k', 'moonshot-v1-32k'],
  zhipu: ['glm-4-flash', 'glm-4-plus'],
  siliconflow: ['deepseek-ai/DeepSeek-V3', 'Qwen/Qwen2.5-72B-Instruct'],
  ollama: ['qwen2.5:7b', 'llama3.1:8b'],
}
const embedPresets: Record<string, { model: string; dim: number }> = {
  openai: { model: 'text-embedding-3-small', dim: 1536 },
  dashscope: { model: 'text-embedding-v3', dim: 1024 },
  zhipu: { model: 'embedding-3', dim: 2048 },
  siliconflow: { model: 'BAAI/bge-m3', dim: 1024 },
  ollama: { model: 'nomic-embed-text', dim: 768 },
}

interface ModelForm {
  provider: string
  baseUrl: string
  model: string
  apiKey: string
  embedModel: string
  embedBaseUrl: string
  embedApiKey: string
  embedDim: number
  rerankModel: string
  rerankBaseUrl: string
  rerankApiKey: string
}

function toForm(m: ModelSettings): ModelForm {
  return {
    provider: m.provider,
    baseUrl: m.baseUrl ?? '',
    model: m.model ?? '',
    apiKey: '',
    embedModel: m.embedModel || 'local-hash',
    embedBaseUrl: m.embedBaseUrl ?? '',
    embedApiKey: '',
    embedDim: m.embedDim || 512,
    rerankModel: m.rerankModel ?? '',
    rerankBaseUrl: m.rerankBaseUrl ?? '',
    rerankApiKey: '',
  }
}

function payload(f: ModelForm) {
  // 密钥留空表示不修改，只有填了才发送
  return {
    provider: f.provider,
    baseUrl: f.baseUrl,
    model: f.model,
    embedModel: f.embedModel,
    embedBaseUrl: f.embedBaseUrl,
    embedDim: Number(f.embedDim) || 0,
    rerankModel: f.rerankModel.trim(),
    rerankBaseUrl: f.rerankModel.trim() ? f.rerankBaseUrl : '',
    ...(f.apiKey ? { apiKey: f.apiKey } : {}),
    ...(f.embedApiKey ? { embedApiKey: f.embedApiKey } : {}),
    ...(f.rerankApiKey && f.rerankModel.trim() ? { rerankApiKey: f.rerankApiKey } : {}),
  }
}

export function ModelSettingsPanel() {
  const [cur, setCur] = useState<ModelSettings | null>(null)
  const [f, setF] = useState<ModelForm | null>(null)
  const [check, setCheck] = useState<ModelCheck | null>(null)
  const [busy, setBusy] = useState('')
  const [err, setErr] = useState('')
  const [msg, setMsg] = useState('')

  const apply = (m: ModelSettings) => {
    setCur(m)
    setF(toForm(m))
  }
  useEffect(() => {
    api.get<ModelSettings>('/api/admin/settings/model').then(apply, (e: ApiError) => setErr(e.message))
  }, [])
  // 换向量模型后在后台重建索引：重建期间每 2 秒刷新进度（只刷新“当前运行”，不动正在编辑的表单）
  useEffect(() => {
    if (!cur?.reindex?.running) return
    const t = setTimeout(() => api.get<ModelSettings>('/api/admin/settings/model').then(setCur, () => {}), 2000)
    return () => clearTimeout(t)
  }, [cur])

  if (!cur || !f) return <section className="card">{err ? <ErrorState error={err} /> : <Loading />}</section>

  const set = (patch: Partial<ModelForm>) => setF({ ...f, ...patch })
  const changeProvider = (p: string) => {
    const preset = embedPresets[p]
    set({
      provider: p,
      baseUrl: '',
      model: chatHints[p]?.[0] ?? '',
      apiKey: '',
      embedModel: preset?.model ?? 'local-hash',
      embedDim: preset?.dim ?? 512,
      embedBaseUrl: '',
      embedApiKey: '',
      rerankModel: '',
      rerankBaseUrl: '',
      rerankApiKey: '',
    })
    setCheck(null)
  }
  const isMock = f.provider === 'mock'
  const localHash = f.embedModel === 'local-hash'
  const sameProvider = f.provider === cur.provider

  const act = async (name: string, fn: () => Promise<void>) => {
    setBusy(name)
    setErr('')
    setMsg('')
    try {
      await fn()
    } catch (e) {
      setErr((e as ApiError).message)
    } finally {
      setBusy('')
    }
  }
  const test = () =>
    act('test', async () => {
      setCheck(null)
      setCheck(await api.post<ModelCheck>('/api/admin/settings/model/test', payload(f)))
    })
  const save = () =>
    act('save', async () => {
      const m = await api.put<ModelSettings>('/api/admin/settings/model', payload(f))
      apply(m)
      setMsg(m.reindex?.running ? '已保存并立即生效。向量模型已切换，正在后台按原文重建知识库索引，期间检索结果可能不全。' : '已保存并立即生效')
    })
  const reset = () => {
    if (!confirm('删除界面里保存的模型配置，改回使用服务器环境变量？')) return
    act('reset', async () => {
      apply(await api.del<ModelSettings>('/api/admin/settings/model'))
      setMsg('已改回使用环境变量')
    })
  }

  return (
    <>
      <section className="card">
        <div className="row between">
          <h3>当前运行</h3>
          <span className={cur.source === 'ui' ? 'chip ok' : 'chip'}>{cur.source === 'ui' ? '使用界面里保存的配置' : '使用服务器环境变量'}</span>
        </div>
        <p>
          对话模型 <code>{cur.running}</code>，向量模型 <code>{cur.runningEmbedder}</code>
          {cur.updatedBy && <small className="muted">　{cur.updatedBy} 于 {fmtTime(cur.updatedAt)} 修改</small>}
        </p>
        {cur.embedFallback && (
          <div className="error-state" role="alert">
            <Icon name="alert" size={16} />
            <div className="grow">
              <b>保存的向量模型用不了，已临时改用本地哈希向量</b>
              <p className="small">{cur.embedFallback}</p>
            </div>
            <button onClick={() => act('retry', async () => { apply(await api.post<ModelSettings>('/api/admin/settings/model/embedder/retry', {})); setMsg('向量模型已恢复') })} disabled={!!busy}>
              {busy === 'retry' ? '检查中…' : '重新检查'}
            </button>
          </div>
        )}
        {cur.reindex && (cur.reindex.running || (cur.reindex.errors?.length ?? 0) > 0) && (
          <div className={cur.reindex.running ? 'notice' : 'error-state'}>
            <div className="grow">
              {cur.reindex.running
                ? <>正在用 <code>{cur.reindex.embedder}</code> 重建知识库索引：{cur.reindex.done} / {cur.reindex.workspaces} 个工作空间，已完成 {cur.reindex.documents} 篇。期间检索结果可能不全。</>
                : <>索引重建完成（{cur.reindex.documents} 篇），但有问题：</>}
              {(cur.reindex.errors ?? []).map((e) => <p key={e} className="small">{e}</p>)}
            </div>
          </div>
        )}
      </section>

      <section className="card form">
        <h3>模型接入</h3>
        <p className="muted">支持所有兼容 OpenAI 接口的模型服务。API Key 加密后保存，页面上只显示尾号。保存后对话模型立即生效，不用重启。</p>
        <label className="field">
          模型服务
          <select value={f.provider} onChange={(e) => changeProvider(e.target.value)}>
            {providerOrder.map((p) => (
              <option key={p} value={p}>{providerNames[p]}</option>
            ))}
          </select>
        </label>
        {!isMock && (
          <>
            <label className="field">
              接口地址
              <input value={f.baseUrl} placeholder={cur.providers[f.provider] || 'https://…/v1'} onChange={(e) => set({ baseUrl: e.target.value })} />
            </label>
            <label className="field">
              对话模型
              <input list="chat-models" value={f.model} placeholder="模型名称" onChange={(e) => set({ model: e.target.value })} />
              <datalist id="chat-models">
                {(chatHints[f.provider] ?? []).map((m) => <option key={m} value={m} />)}
              </datalist>
            </label>
            <label className="field">
              API Key
              <input
                type="password"
                autoComplete="new-password"
                value={f.apiKey}
                placeholder={sameProvider && cur.apiKeyHint ? `${cur.apiKeyHint}，留空表示不修改` : f.provider === 'ollama' ? '本地模型一般不需要' : '粘贴 API Key'}
                onChange={(e) => set({ apiKey: e.target.value })}
              />
            </label>

            <h4>向量模型（知识库检索用）</h4>
            <label className="field">
              向量模型
              <input list="embed-models" value={f.embedModel} onChange={(e) => set({ embedModel: e.target.value })} />
              <datalist id="embed-models">
                <option value="local-hash">本地哈希（离线，检索效果一般）</option>
                {embedPresets[f.provider] && <option value={embedPresets[f.provider].model} />}
              </datalist>
              <small className="muted">填 local-hash 表示不调用接口，用本地哈希向量；正式使用建议填服务商的向量模型。</small>
            </label>
            {!localHash && (
              <>
                <label className="field">
                  向量维度
                  <input type="number" min={1} max={8192} value={f.embedDim} onChange={(e) => set({ embedDim: Number(e.target.value) })} />
                </label>
                <label className="field">
                  向量接口地址（可选，默认和对话模型相同）
                  <input value={f.embedBaseUrl} placeholder="留空表示和对话模型相同" onChange={(e) => set({ embedBaseUrl: e.target.value })} />
                </label>
                <label className="field">
                  向量接口 API Key（可选）
                  <input
                    type="password"
                    autoComplete="new-password"
                    value={f.embedApiKey}
                    placeholder={sameProvider && cur.embedApiKeyHint ? `${cur.embedApiKeyHint}，留空表示不修改` : '留空表示和对话模型相同'}
                    onChange={(e) => set({ embedApiKey: e.target.value })}
                  />
                </label>
              </>
            )}

            <h4>重排模型（可选）</h4>
            <label className="field">
              重排模型
              <input list="rerank-models" value={f.rerankModel} placeholder="不填表示不用；例如 BAAI/bge-reranker-v2-m3" onChange={(e) => set({ rerankModel: e.target.value })} />
              <datalist id="rerank-models">
                <option value="BAAI/bge-reranker-v2-m3" />
                <option value="gte-rerank" />
                <option value="jina-reranker-v2-base-multilingual" />
              </datalist>
              <small className="muted">走 OpenAI 兼容的 /rerank 接口。配置后可在 知识库 → 检索配置 里把重排改成“重排模型”。</small>
            </label>
            {f.rerankModel.trim() && (
              <>
                <label className="field">
                  重排接口地址（可选，默认和对话模型相同）
                  <input value={f.rerankBaseUrl} placeholder="例如 https://api.siliconflow.cn/v1" onChange={(e) => set({ rerankBaseUrl: e.target.value })} />
                </label>
                <label className="field">
                  重排接口 API Key（可选）
                  <input
                    type="password"
                    autoComplete="new-password"
                    value={f.rerankApiKey}
                    placeholder={sameProvider && cur.rerankApiKeyHint ? `${cur.rerankApiKeyHint}，留空表示不修改` : '地址和对话模型相同时，留空表示用对话模型的 Key'}
                    onChange={(e) => set({ rerankApiKey: e.target.value })}
                  />
                </label>
              </>
            )}
          </>
        )}
        <div className="row end">
          {cur.source === 'ui' && <button onClick={reset} disabled={!!busy}>改回环境变量</button>}
          <button onClick={test} disabled={!!busy}>{busy === 'test' ? '测试中…' : '测试连接'}</button>
          <button className="primary" onClick={save} disabled={!!busy}>{busy === 'save' ? '保存中…' : '保存'}</button>
        </div>
        {err && <div className="error">{err}</div>}
        {msg && <div className="notice">{msg}</div>}
        {check && (
          <div className={check.ok && (check.embedOk || localHash) && (check.rerankOk || !f.rerankModel.trim()) ? 'notice' : 'error'}>
            <div>对话模型：{check.ok ? `可用，${check.latencyMs} 毫秒，回复「${check.reply}」` : `失败：${check.error}`}</div>
            <div>向量模型：{check.embedOk ? `可用，${check.embedDim} 维` : `失败：${check.embedError}`}</div>
            {f.rerankModel.trim() && <div>重排模型：{check.rerankOk ? '可用，相关文本排在前面' : `失败：${check.rerankError}`}</div>}
          </div>
        )}
      </section>
    </>
  )
}

const sourceName: Record<ConnectorStatus['source'], string> = { file: '配置文件', ui: '界面添加', sql: '业务数据库' }

export function ConnectorsPanel() {
  const [data, setData] = useState<ConnectorsBody | null>(null)
  const [checks, setChecks] = useState<Record<string, ConnectorCheck | 'busy'>>({})
  const [editing, setEditing] = useState<string | null>(null) // '' 表示新建
  const [spec, setSpec] = useState('')
  const [v, setV] = useState({ name: '', value: '', secret: true })
  const [err, setErr] = useState('')
  const [msg, setMsg] = useState('')

  const load = () => api.get<ConnectorsBody>('/api/admin/connectors').then(setData, (e: ApiError) => setErr(e.message))
  useEffect(() => {
    load()
  }, [])

  const run = async (fn: () => Promise<ConnectorsBody>, ok: string) => {
    setErr('')
    setMsg('')
    try {
      setData(await fn())
      setMsg(ok)
      return true
    } catch (e) {
      setErr((e as ApiError).message)
      return false
    }
  }

  if (!data) return <section className="card">{err ? <ErrorState error={err} /> : <Loading />}</section>

  const test = async (name: string) => {
    setChecks({ ...checks, [name]: 'busy' })
    try {
      const r = await api.post<ConnectorCheck>(`/api/admin/connectors/${name}/test`)
      setChecks((c) => ({ ...c, [name]: r }))
    } catch (e) {
      setChecks((c) => ({ ...c, [name]: { ok: false, latencyMs: 0, error: (e as ApiError).message } }))
    }
  }
  const toggle = (c: ConnectorStatus) =>
    run(() => api.post(`/api/admin/connectors/${c.name}/enable`, { enabled: c.disabled }), `${c.disabled ? '已启用' : '已停用'} ${c.name}`)
  const remove = (c: ConnectorStatus) => {
    if (confirm(`删除连接器 ${c.name}？智能体将不能再调用它的接口。`)) run(() => api.del(`/api/admin/connectors/${c.name}`), `已删除 ${c.name}`)
  }
  const saveSpec = async () => {
    const ok =
      editing === ''
        ? await run(() => api.post('/api/admin/connectors', { spec }), '已添加连接器')
        : await run(() => api.put(`/api/admin/connectors/${editing}`, { spec }), `已更新 ${editing}`)
    if (ok) setEditing(null)
  }
  const saveVar = async () => {
    const ok = await run(() => api.put(`/api/admin/vars/${v.name.trim()}`, { value: v.value, secret: v.secret }), `已保存变量 ${v.name.trim()}`)
    if (ok) setV({ name: '', value: '', secret: true })
  }
  const removeVar = (name: string) => {
    if (confirm(`删除变量 ${name}？引用它的连接器可能会停止工作。`)) run(() => api.del(`/api/admin/vars/${name}`), `已删除变量 ${name}`)
  }

  return (
    <>
      <section className="card">
        <div className="row between">
          <h3>业务系统连接器</h3>
          <div className="row">
            <button onClick={() => run(() => api.post('/api/admin/connectors/reload'), '已重新加载（包括 connectors.yaml）')}>重新加载</button>
            <button className="primary" onClick={() => { setEditing(''); setSpec(data.example) }}>添加连接器</button>
          </div>
        </div>
        <p className="muted">连接器把业务系统的接口变成智能体可以调用的工具。只读接口自动执行；写操作（risk: write）执行前会请用户确认。修改后立即生效，不用重启。</p>
        <div className="table-wrap">
          <table>
            <thead>
              <tr><th>名称</th><th>来源</th><th>地址</th><th>状态</th><th></th></tr>
            </thead>
            <tbody>
              {data.connectors.map((c) => {
                const chk = checks[c.name]
                return (
                  <tr key={c.name}>
                    <td>
                      <strong>{c.name}</strong>
                      <div><small className="muted">{c.description}</small></div>
                    </td>
                    <td className="nowrap"><span className="chip">{sourceName[c.source]}</span></td>
                    <td className="source-cell"><small title={c.baseUrl}>{c.baseUrl}</small></td>
                    <td>
                      {c.loaded ? (
                        <span className="chip ok" title={c.tools.join('、')}>已加载 {c.tools.length} 个接口</span>
                      ) : c.disabled ? (
                        <span className="chip">已停用</span>
                      ) : (
                        <span className="chip bad" title={c.reason}>未加载</span>
                      )}
                      {!c.loaded && !c.disabled && c.reason && <div><small className="muted">{c.reason}</small></div>}
                      {chk === 'busy' && <div><small className="muted">测试中…</small></div>}
                      {chk && chk !== 'busy' && (
                        <div>
                          <small className={chk.ok ? '' : 'error-text'}>
                            {chk.ok ? `连接正常${chk.tool ? `（调用 ${chk.tool}，${chk.latencyMs} 毫秒）` : ''}：${chk.result}` : `连接失败：${chk.error}`}
                          </small>
                        </div>
                      )}
                    </td>
                    <td className="actions">
                      {c.loaded && <button className="link" onClick={() => test(c.name)}>测试</button>}
                      <button className="link" onClick={() => toggle(c)}>{c.disabled ? '启用' : '停用'}</button>
                      {c.source === 'ui' && (
                        <>
                          <button className="link" onClick={() => { setEditing(c.name); setSpec(c.spec ?? '') }}>编辑</button>
                          <button className="link danger" onClick={() => remove(c)}>删除</button>
                        </>
                      )}
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      </section>

      {err && <div className="error">{err}</div>}
      {msg && <div className="notice">{msg}</div>}

      {editing !== null && (
        <section className="card">
          <h3>{editing === '' ? '添加连接器' : `编辑 ${editing}`}</h3>
          <p className="muted">
            格式和 connectors.yaml 里的一项相同。地址和令牌写成 <code>{'${变量名}'}</code>，在下面的“变量”里设置；令牌请勾选“加密保存”。
            写操作的接口加上 <code>risk: write</code>，智能体调用前会请用户确认。
          </p>
          <textarea rows={18} spellCheck={false} className="mono" value={spec} onChange={(e) => setSpec(e.target.value)} />
          <div className="row end">
            <button onClick={() => setEditing(null)}>取消</button>
            <button className="primary" onClick={saveSpec}>保存</button>
          </div>
        </section>
      )}

      <section className="card">
        <h3>变量</h3>
        <p className="muted">
          连接器定义里用 <code>{'${变量名}'}</code> 引用。加密保存的变量（令牌、密码）只显示尾号。
          界面添加的连接器只能用这里的变量；connectors.yaml 里的连接器还能用服务器环境变量，同名时这里优先。
        </p>
        <div className="table-wrap">
          <table>
            <thead>
              <tr><th>名称</th><th>值</th><th>修改</th><th></th></tr>
            </thead>
            <tbody>
              {data.vars.length === 0 && (
                <tr><td colSpan={4} className="muted">还没有变量</td></tr>
              )}
              {data.vars.map((x) => (
                <tr key={x.name}>
                  <td className="nowrap"><code>{x.name}</code></td>
                  <td>{x.secret ? <><span className="chip mid">加密</span><small>{x.hint}</small></> : <small>{x.value}</small>}</td>
                  <td className="nowrap"><small>{x.updatedBy} {fmtTime(x.updatedAt)}</small></td>
                  <td className="actions">
                    <button className="link" onClick={() => setV({ name: x.name, value: x.secret ? '' : x.value ?? '', secret: x.secret })}>修改</button>
                    <button className="link danger" onClick={() => removeVar(x.name)}>删除</button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
        <div className="row" style={{ marginTop: 12 }}>
          <input placeholder="变量名，例如 CRM_TOKEN" value={v.name} onChange={(e) => setV({ ...v, name: e.target.value.toUpperCase() })} />
          <input
            className="grow"
            type={v.secret ? 'password' : 'text'}
            autoComplete="new-password"
            placeholder="值"
            value={v.value}
            onChange={(e) => setV({ ...v, value: e.target.value })}
          />
          <label className="check">
            <input type="checkbox" checked={v.secret} onChange={(e) => setV({ ...v, secret: e.target.checked })} />
            加密保存
          </label>
          <button className="primary" onClick={saveVar} disabled={!v.name.trim()}>保存变量</button>
        </div>
      </section>
    </>
  )
}
