// 工作流页：左边是流程列表，右边是可视化编辑器（编排、运行记录、版本、触发方式）。
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { api, atLeast, type AgentProfile, type Job, type ToolInfo, type WorkflowDef, type WorkflowRun } from '../api'
import { useSession } from '../session'
import { Empty, ErrorState, Icon, Loading, Spinner, useToast } from '../ui'
import Canvas, { type Selection } from './workflows/Canvas'
import { FlowInspector, NodeInspector } from './workflows/Inspector'
import {
  blank,
  connect,
  describeSchedule,
  disconnect,
  insertStep,
  layout,
  meta,
  normalize,
  PALETTE_GROUPS,
  removeStep,
  renameStep,
  serialize,
} from './workflows/model'
import { RunsTab, TriggersTab, VersionsTab } from './workflows/Panels'
import { RunForm, RunView } from './workflows/RunPanel'

type Tab = 'design' | 'runs' | 'versions' | 'triggers'
const SAMPLES: Record<string, string> = { ticket_id: 'T-1001', order_id: 'SO-20261208' }
const reID = /^[a-z0-9][a-z0-9_-]{1,63}$/
const reStep = /^[A-Za-z][A-Za-z0-9_-]{0,63}$/

export default function WorkflowsPage() {
  const role = useSession().role
  const canEdit = atLeast(role, 'member')
  const isAdmin = atLeast(role, 'admin')

  const [defs, setDefs] = useState<WorkflowDef[] | null>(null)
  const [loadErr, setLoadErr] = useState<unknown>(null)
  const [jobs, setJobs] = useState<Job[]>([])
  const [tools, setTools] = useState<ToolInfo[]>([])
  const [agents, setAgents] = useState<AgentProfile[]>([])
  const [templates, setTemplates] = useState<WorkflowDef[]>([])
  const [q, setQ] = useState('')
  const [sel, setSel] = useState('')
  const [creating, setCreating] = useState(false)

  const loadList = useCallback(async (pick?: string) => {
    setLoadErr(null)
    try {
      const d = await api.get<WorkflowDef[]>('/api/workflows')
      setDefs(d)
      setSel((cur) => (pick && d.some((x) => x.id === pick) ? pick : cur && d.some((x) => x.id === cur) ? cur : d[0]?.id ?? ''))
    } catch (e) {
      setLoadErr(e)
    }
    api.get<Job[]>('/api/automation/jobs').then(setJobs, () => {})
  }, [])

  useEffect(() => {
    loadList()
    api.get<ToolInfo[]>('/api/tools').then(setTools, () => {})
    api.get<AgentProfile[]>('/api/agents').then(setAgents, () => {})
    api.get<WorkflowDef[]>('/api/workflow-templates').then(setTemplates, () => {})
  }, [loadList])

  const editorRef = useRef<{ dirty: boolean }>({ dirty: false })
  const pick = (id: string) => {
    if (id === sel) return
    if (editorRef.current.dirty && !confirm('当前流程有未保存的修改，切换后会丢失。继续？')) return
    editorRef.current.dirty = false
    setSel(id)
  }

  const shown = useMemo(() => {
    const k = q.trim().toLowerCase()
    const list = (defs ?? []).filter((d) => !k || `${d.name} ${d.id} ${d.category ?? ''} ${d.description}`.toLowerCase().includes(k))
    const groups: Record<string, WorkflowDef[]> = {}
    for (const d of list) (groups[d.category || '未分类'] ??= []).push(d)
    return Object.entries(groups).sort(([a], [b]) => (a === '未分类' ? 1 : b === '未分类' ? -1 : a.localeCompare(b, 'zh')))
  }, [defs, q])

  return (
    <div className="page wf-page">
      <header className="page-head wf-head">
        <div className="page-title">
          <span className="page-icon"><Icon name="flow" size={18} /></span>
          <div>
            <h2>工作流编排</h2>
            <p className="muted small">拖拽节点编排业务流程，支持工具事件联动、定时与 Webhook 触发，内置审批与通知。</p>
          </div>
        </div>
        {canEdit && (
          <div className="row page-actions">
            <button className="primary" onClick={() => setCreating(true)}><Icon name="plus" size={14} /> 新建流程</button>
          </div>
        )}
      </header>

      {loadErr ? (
        <ErrorState error={loadErr} retry={() => loadList()} />
      ) : !defs ? (
        <Loading lines={5} />
      ) : (
        <div className="wf-layout">
          <aside className="wf-list">
            <div className="wf-search">
              <Icon name="search" size={14} />
              <input placeholder="搜索流程" aria-label="搜索流程" value={q} onChange={(e) => setQ(e.target.value)} />
            </div>
            {shown.map(([g, list]) => (
              <div key={g} className="wf-list-group">
                <div className="nav-label">{g}</div>
                {list.map((d) => (
                  <button key={d.id} className={`list-item ${d.id === sel ? 'active' : ''}`} onClick={() => pick(d.id)}>
                    <b>{d.name || d.id}</b>
                    <small className="muted">
                      {d.steps.length} 步
                      {d.onTool ? ` · 联动 ${d.onTool}` : ''}
                      {d.schedule ? ` · ${describeSchedule(d.schedule)}` : ''}
                      {d.webhook ? ' · Webhook' : ''}
                    </small>
                    <span className="wf-tags">
                      {d.builtin && !d.customized && <span className="chip">内置</span>}
                      {d.customized && <span className="chip mid">已修改</span>}
                      {d.version ? <span className="chip">v{d.version}</span> : null}
                    </span>
                  </button>
                ))}
              </div>
            ))}
            {shown.length === 0 && <Empty icon="search" title={q ? '没有匹配的流程' : '还没有流程'} desc={q ? '换个关键词试试' : '点「新建流程」从空白或模板开始'} />}
          </aside>

          {sel && defs.some((d) => d.id === sel) ? (
            <Editor
              key={sel}
              id={sel}
              canEdit={canEdit}
              isAdmin={isAdmin}
              tools={tools}
              agents={agents}
              jobs={jobs}
              guard={editorRef}
              onSaved={(id) => loadList(id)}
              onDeleted={() => loadList('')}
            />
          ) : (
            <section className="card grow">
              <Empty icon="flow" title="选择或新建一个流程" desc="左边是这个空间的所有流程。" action={canEdit ? <button className="primary" onClick={() => setCreating(true)}>新建流程</button> : undefined} />
            </section>
          )}
        </div>
      )}

      {creating && (
        <NewDialog
          templates={templates}
          existing={(defs ?? []).map((d) => d.id)}
          onClose={() => setCreating(false)}
          onCreated={(id) => {
            setCreating(false)
            editorRef.current.dirty = false
            loadList(id)
          }}
        />
      )}
    </div>
  )
}

function NewDialog({ templates, existing, onClose, onCreated }: { templates: WorkflowDef[]; existing: string[]; onClose: () => void; onCreated: (id: string) => void }) {
  const [tpl, setTpl] = useState('')
  const [name, setName] = useState('')
  const [id, setId] = useState('')
  const [touched, setTouched] = useState(false)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const autoId = (n: string) => {
    const ascii = n.toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '')
    let base = ascii.length >= 2 ? ascii.slice(0, 40) : tpl ? `${tpl}-copy` : 'flow'
    if (!/^[a-z0-9]/.test(base)) base = `f${base}`
    let out = base
    for (let i = 2; existing.includes(out); i++) out = `${base}-${i}`
    return out
  }
  const finalId = touched ? id : autoId(name)
  const idErr = finalId && !reID.test(finalId) ? 'ID 只能用小写字母、数字、- 和 _，2 到 64 个字符' : existing.includes(finalId) ? '这个 ID 已经被占用' : ''
  const submit = async () => {
    setBusy(true)
    setErr('')
    try {
      const body = tpl ? { template: tpl, definition: { id: finalId, name } } : { definition: blank(finalId, name || finalId) }
      await api.post('/api/workflows', body)
      onCreated(finalId)
    } catch (e) {
      setErr((e as Error).message)
    } finally {
      setBusy(false)
    }
  }
  return (
    <div className="modal-mask" onClick={onClose}>
      <div className="modal wf-new" role="dialog" aria-modal="true" aria-label="新建流程" onClick={(e) => e.stopPropagation()}>
        <h3>新建流程</h3>
        <div className="wf-templates">
          <button className={`wf-tpl ${tpl === '' ? 'active' : ''}`} onClick={() => setTpl('')}>
            <Icon name="plus" size={16} />
            <b>空白流程</b>
            <small className="muted">从零开始搭建</small>
          </button>
          {templates.map((t) => (
            <button key={t.id} className={`wf-tpl ${tpl === t.id ? 'active' : ''}`} onClick={() => setTpl(t.id)}>
              <Icon name="flow" size={16} />
              <b>{t.name}</b>
              <small className="muted">{t.description || `${t.steps.length} 个节点`}</small>
            </button>
          ))}
        </div>
        <label className="wf-field">
          <span className="wf-field-label">名称</span>
          <input autoFocus value={name} placeholder={tpl ? '留空时用模板名称' : '例如：订单同步'} onChange={(e) => setName(e.target.value)} aria-label="流程名称" />
        </label>
        <label className="wf-field">
          <span className="wf-field-label">ID</span>
          <input className="mono" value={finalId} onChange={(e) => { setTouched(true); setId(e.target.value) }} aria-label="流程 ID" />
          <small className={idErr ? 'error' : 'muted'}>{idErr || 'Webhook 地址和接口里用它，创建后不能改'}</small>
        </label>
        {err && <p className="error">{err}</p>}
        <div className="row end">
          <button onClick={onClose}>取消</button>
          <button className="primary" onClick={submit} disabled={busy || !finalId || !!idErr}>{busy ? <Spinner /> : null} 创建</button>
        </div>
      </div>
    </div>
  )
}

function Editor({
  id,
  canEdit,
  isAdmin,
  tools,
  agents,
  jobs,
  guard,
  onSaved,
  onDeleted,
}: {
  id: string
  canEdit: boolean
  isAdmin: boolean
  tools: ToolInfo[]
  agents: AgentProfile[]
  jobs: Job[]
  guard: React.MutableRefObject<{ dirty: boolean }>
  onSaved: (id: string) => void
  onDeleted: () => void
}) {
  const toast = useToast()
  const [saved, setSaved] = useState<WorkflowDef | null>(null)
  const [err, setErr] = useState<unknown>(null)
  const [draft, setDraftRaw] = useState<WorkflowDef | null>(null)
  const [past, setPast] = useState<WorkflowDef[]>([])
  const [future, setFuture] = useState<WorkflowDef[]>([])
  const [selection, setSelection] = useState<Selection>(null)
  const [tab, setTab] = useState<Tab>('design')
  const [panel, setPanel] = useState<'inspect' | 'run'>('inspect')
  const [inputs, setInputs] = useState<Record<string, string>>({})
  const [run, setRun] = useState<WorkflowRun | null>(null)
  const [busy, setBusy] = useState(false)
  const [saving, setSaving] = useState(false)
  const [refresh, setRefresh] = useState(0)
  const [viewing, setViewing] = useState<number | null>(null)
  const [yaml, setYaml] = useState<string | null>(null)
  const [problem, setProblem] = useState('')
  const dragStart = useRef<WorkflowDef | null>(null)

  const load = useCallback(async () => {
    setErr(null)
    try {
      const d = await api.get<WorkflowDef>(`/api/workflows/${id}`)
      setSaved(d)
      setDraftRaw(normalize(d))
      setPast([])
      setFuture([])
      setViewing(null)
      const init: Record<string, string> = {}
      d.inputs?.forEach((i) => (init[i.name] = i.default ?? SAMPLES[i.name] ?? ''))
      setInputs(init)
    } catch (e) {
      setErr(e)
    }
  }, [id])
  useEffect(() => {
    load()
  }, [load])

  const savedKey = useMemo(() => (saved ? JSON.stringify(serialize(normalize(saved))) : ''), [saved])
  const draftKey = useMemo(() => (draft ? JSON.stringify(serialize(draft)) : ''), [draft])
  const dirty = !!draft && !!saved && viewing === null && draftKey !== savedKey
  guard.current.dirty = dirty

  // 离开页面前提醒保存
  useEffect(() => {
    if (!dirty) return
    const h = (e: BeforeUnloadEvent) => e.preventDefault()
    window.addEventListener('beforeunload', h)
    return () => window.removeEventListener('beforeunload', h)
  }, [dirty])

  const edit = useCallback((next: WorkflowDef) => {
    setDraftRaw((cur) => {
      if (cur) {
        setPast((p) => [...p.slice(-49), cur])
        setFuture([])
      }
      return next
    })
  }, [])
  const undo = () => {
    if (!past.length || !draft) return
    setFuture((f) => [draft, ...f])
    setDraftRaw(past[past.length - 1])
    setPast((p) => p.slice(0, -1))
  }
  const redo = () => {
    if (!future.length || !draft) return
    setPast((p) => [...p, draft])
    setDraftRaw(future[0])
    setFuture((f) => f.slice(1))
  }

  // 运行中时轮询
  useEffect(() => {
    if (!run || run.status !== 'running') return
    const t = setTimeout(
      () =>
        api.get<WorkflowRun>(`/api/workflow-runs/${run.id}`).then((r) => {
          setRun(r)
          if (r.status !== 'running') setRefresh((n) => n + 1)
        }, () => {}),
      700,
    )
    return () => clearTimeout(t)
  }, [run])

  const readOnly = !canEdit || viewing !== null

  // 键盘：删除、撤销、重做、保存
  const keyRef = useRef<(e: KeyboardEvent) => void>(() => {})
  keyRef.current = (e: KeyboardEvent) => {
    if (tab !== 'design' || !draft) return
    const t = e.target as HTMLElement
    const typing = t.closest?.('input, textarea, select, [contenteditable]')
    const mod = e.ctrlKey || e.metaKey
    if (mod && e.key.toLowerCase() === 's') {
      e.preventDefault()
      if (!readOnly && dirty) save()
      return
    }
    if (typing || readOnly || document.querySelector('.modal-mask')) return
    if (mod && e.key.toLowerCase() === 'z') {
      e.preventDefault()
      if (e.shiftKey) redo()
      else undo()
    } else if (mod && e.key.toLowerCase() === 'y') {
      e.preventDefault()
      redo()
    } else if ((e.key === 'Delete' || e.key === 'Backspace') && selection) {
      e.preventDefault()
      if (selection.kind === 'node') edit(removeStep(draft, selection.id))
      else edit(disconnect(draft, selection.edge))
      setSelection(null)
    } else if (e.key === 'Escape') setSelection(null)
  }
  useEffect(() => {
    const h = (e: KeyboardEvent) => keyRef.current(e)
    window.addEventListener('keydown', h)
    return () => window.removeEventListener('keydown', h)
  }, [])

  if (err) return <section className="card grow"><ErrorState error={err} retry={load} /></section>
  if (!draft || !saved) return <section className="card grow"><Loading lines={6} /></section>

  const status: Record<string, string> = {}
  ;(run?.steps ?? []).forEach((s) => (status[s.id] = s.status))
  const selectedStep = selection?.kind === 'node' ? draft.steps.find((s) => s.id === selection.id) : undefined
  const lastResult = selectedStep ? [...(run?.steps ?? [])].reverse().find((s) => s.id === selectedStep.id) : undefined

  const add = (type: string, at?: { x: number; y: number }) => {
    const after = at ? null : selectedStep?.id ?? draft.steps[draft.steps.length - 1]?.id ?? null
    const [next, nid] = insertStep(draft, type, after, at)
    edit(next)
    setSelection({ kind: 'node', id: nid })
    setPanel('inspect')
  }

  const check = async (d: WorkflowDef): Promise<boolean> => {
    const r = await api.post<{ ok: boolean; error?: string }>('/api/workflows/validate', d)
    setProblem(r.ok ? '' : r.error ?? '')
    return r.ok
  }

  async function save() {
    if (!draft || !saved) return
    const body = serialize(draft)
    setSaving(true)
    try {
      if (!(await check(body))) {
        toast('流程还有问题，先改好再保存', 'error')
        return
      }
      const note = prompt('这次改了什么？（可以不填）', '')
      if (note === null) return
      const d = await api.put<WorkflowDef>(`/api/workflows/${id}`, { definition: body, baseVersion: saved.version ?? 0, note })
      setSaved(d)
      setDraftRaw(normalize(d))
      setViewing(null)
      setRefresh((n) => n + 1)
      toast(`已保存为版本 ${d.version}`)
      onSaved(id)
    } catch (e) {
      toast((e as { status?: number }).status === 409 ? '别人刚保存过这个流程，请刷新页面后再改' : (e as Error).message, 'error')
    } finally {
      setSaving(false)
    }
  }

  const startRun = async (test: boolean) => {
    setBusy(true)
    setProblem('')
    try {
      if (test) {
        const body = serialize(draft)
        if (!(await check(body))) return
        setRun(await api.post<WorkflowRun>('/api/workflows/test-run', { definition: body, inputs, async: true }))
      } else {
        setRun(await api.post<WorkflowRun>(`/api/workflows/${id}/run`, { inputs, async: true }))
      }
      setPanel('run')
      setSelection(null)
      setRefresh((n) => n + 1)
    } catch (e) {
      toast((e as Error).message, 'error')
    } finally {
      setBusy(false)
    }
  }

  const approve = async (ok: boolean) => {
    if (!run) return
    setBusy(true)
    try {
      setRun(await api.post<WorkflowRun>(`/api/workflow-runs/${run.id}/approve`, { approve: ok, note: ok ? '同意' : '驳回', async: true }))
      setRefresh((n) => n + 1)
    } catch (e) {
      toast((e as Error).message, 'error')
    } finally {
      setBusy(false)
    }
  }

  const remove = async () => {
    const msg = saved.customized ? '删除你的修改，恢复成内置版本？' : `删除流程「${saved.name}」和它的所有版本？运行记录会保留。`
    if (!confirm(msg)) return
    try {
      const r = await api.del<{ restoredBuiltin: boolean }>(`/api/workflows/${id}`)
      toast(r.restoredBuiltin ? '已恢复成内置版本' : '已删除')
      guard.current.dirty = false
      if (r.restoredBuiltin) {
        load()
        onSaved(id)
      } else onDeleted()
    } catch (e) {
      toast((e as Error).message, 'error')
    }
  }

  const exportYaml = async () => {
    try {
      setYaml((await api.get<{ yaml: string }>(`/api/workflows/${id}/yaml`)).yaml)
    } catch (e) {
      toast((e as Error).message, 'error')
    }
  }
  const importYaml = async (text: string) => {
    try {
      const d = await api.post<WorkflowDef>('/api/workflows/parse-yaml', { yaml: text })
      edit(normalize({ ...d, id }))
      setYaml(null)
      toast(d.id !== id ? `已导入（ID 保持为 ${id}），保存后生效` : '已导入，保存后生效')
    } catch (e) {
      toast((e as Error).message, 'error')
    }
  }

  return (
    <div className="wf-editor">
      <div className="wf-toolbar">
        <div className="wf-title">
          <b>{draft.name || id}</b>
          <small className="muted mono">{id}</small>
          {viewing !== null ? (
            <span className="chip mid">{viewing < 0 ? '试运行时的草稿' : `正在查看版本 ${viewing}`}</span>
          ) : saved.version ? (
            <span className="chip">v{saved.version}</span>
          ) : saved.builtin ? (
            <span className="chip">内置</span>
          ) : null}
          {dirty && <span className="chip mid">未保存</span>}
        </div>
        <div className="seg wf-tabs" role="tablist">
          {([
            ['design', '编排'],
            ['runs', '运行记录'],
            ['versions', '版本'],
            ['triggers', '触发方式'],
          ] as [Tab, string][]).map(([k, l]) => (
            <button key={k} role="tab" aria-selected={tab === k} className={tab === k ? 'active' : ''} onClick={() => setTab(k)}>
              {l}
            </button>
          ))}
        </div>
        <div className="row wf-actions">
          {viewing !== null && <button onClick={() => { setDraftRaw(normalize(saved)); setViewing(null) }}>回到当前版本</button>}
          {canEdit && viewing === null && (
            <>
              <button className="icon-btn" title="撤销（Ctrl+Z）" aria-label="撤销" disabled={!past.length} onClick={undo}><Icon name="history" size={14} /></button>
              <button className="icon-btn" title="重做（Ctrl+Shift+Z）" aria-label="重做" disabled={!future.length} onClick={redo}><Icon name="refresh" size={14} /></button>
            </>
          )}
          <button
            onClick={() => {
              setTab('design')
              setPanel('run')
              // 不需要填输入时直接运行：有未保存的修改就试运行草稿，否则运行已保存的版本
              const needInput = (draft.inputs ?? []).some((i) => i.required && !(inputs[i.name] ?? '').trim())
              if (!needInput && canEdit && !busy && run?.status !== 'running') startRun(dirty || viewing !== null)
            }}
            disabled={busy || run?.status === 'running'}
            title={(draft.inputs ?? []).some((i) => i.required) ? '填写输入后运行' : dirty ? '按编辑器里的内容试运行' : '运行已保存的版本'}
          >
            {run?.status === 'running' ? <Spinner /> : <Icon name="play" size={14} />} {run?.status === 'running' ? '运行中' : '运行'}
          </button>
          {canEdit && viewing === null && (
            <button className="primary" onClick={save} disabled={!dirty || saving}>
              {saving ? <Spinner /> : <Icon name="check" size={14} />} 保存
            </button>
          )}
          <details className="wf-more">
            <summary className="icon-btn" aria-label="更多操作" title="更多操作">···</summary>
            <div className="wf-menu">
              <button onClick={exportYaml}><Icon name="download" size={14} /> 导出 YAML</button>
              {canEdit && <button onClick={() => setYaml('')}><Icon name="upload" size={14} /> 导入 YAML</button>}
              {isAdmin && (saved.customized || !saved.builtin) && (
                <button className="danger" onClick={remove}><Icon name="trash" size={14} /> {saved.customized ? '恢复成内置版本' : '删除流程'}</button>
              )}
            </div>
          </details>
        </div>
      </div>

      {problem && tab === 'design' && (
        <p className="notice wf-problem">
          <Icon name="alert" size={14} /> {problem}
          <button className="link" onClick={() => setProblem('')}>知道了</button>
        </p>
      )}

      {tab === 'design' && (
        <div className={`wf-design ${readOnly ? 'readonly' : ''}`}>
          {!readOnly && (
            <div className="wf-palette" aria-label="节点">
              {PALETTE_GROUPS.map((g) => (
                <div key={g.title} className="wf-palette-group">
                  <div className="nav-label">{g.title}</div>
                  {g.types.map((t) => {
                    const m = meta(t)
                    return (
                      <button
                        key={t}
                        className="wf-palette-item"
                        draggable
                        title={m.desc}
                        onDragStart={(e) => {
                          e.dataTransfer.setData('application/x-wf-node', t)
                          e.dataTransfer.effectAllowed = 'copy'
                        }}
                        onClick={() => add(t)}
                      >
                        <span className={`wf-node-icon tone-${m.tone}`}><Icon name={m.icon} size={13} /></span>
                        {m.label}
                      </button>
                    )
                  })}
                </div>
              ))}
            </div>
          )}

          <Canvas
            def={draft}
            selected={selection}
            status={status}
            current={run?.status === 'running' || run?.status === 'waiting_approval' ? run.current : undefined}
            readOnly={readOnly}
            onSelect={(s) => {
              setSelection(s)
              if (s) setPanel('inspect')
            }}
            onMove={(sid, x, y, done) => {
              if (!dragStart.current) dragStart.current = draft
              const next = { ...draft, steps: draft.steps.map((s) => (s.id === sid ? { ...s, position: { x, y } } : s)) }
              if (done) {
                const before = dragStart.current
                dragStart.current = null
                setPast((p) => [...p.slice(-49), before])
                setFuture([])
              }
              setDraftRaw(next)
            }}
            onConnect={(from, to, kind) => edit(connect(draft, from, to, kind))}
            onDropType={(t, x, y) => add(t, { x, y })}
            onLayout={() => edit(layout(draft))}
          />

          <aside className="wf-inspector">
            <div className="seg wf-panel-tabs">
              <button className={panel === 'inspect' ? 'active' : ''} onClick={() => setPanel('inspect')}>配置</button>
              <button className={panel === 'run' ? 'active' : ''} onClick={() => setPanel('run')}>
                运行与结果{run ? <span className={`wf-dot ${run.status}`} /> : null}
              </button>
            </div>
            {panel === 'run' ? (
              <div className="wf-inspector-body">
                <RunForm def={draft} inputs={inputs} setInputs={setInputs} busy={busy || run?.status === 'running'} canRun={canEdit} dirty={dirty || viewing !== null} onRun={() => startRun(false)} onTest={() => startRun(true)} />
                {run && (
                  <RunView
                    run={run}
                    def={draft}
                    busy={busy}
                    canRun={canEdit}
                    onApprove={approve}
                    onPick={(sid) => {
                      setSelection({ kind: 'node', id: sid })
                      setPanel('inspect')
                    }}
                  />
                )}
              </div>
            ) : selection?.kind === 'edge' ? (
              <div className="wf-inspector-body">
                <div className="wf-inspector-head">
                  <span className="wf-node-icon tone-gray"><Icon name="branch" size={14} /></span>
                  <div>
                    <b>连线</b>
                    <small className="muted">
                      {selection.edge.from} → {selection.edge.to}
                      {selection.edge.kind === 'then' ? '（条件成立）' : selection.edge.kind === 'else' ? '（条件不成立）' : ''}
                    </small>
                  </div>
                </div>
                {!readOnly && (
                  <button className="danger" onClick={() => { edit(disconnect(draft, selection.edge)); setSelection(null) }}>
                    <Icon name="trash" size={14} /> 删除这条连线
                  </button>
                )}
                <p className="muted small">没有连出去的节点运行到它时流程就结束。</p>
              </div>
            ) : selectedStep ? (
              <NodeInspector
                key={selectedStep.id}
                def={draft}
                step={selectedStep}
                readOnly={readOnly}
                tools={tools}
                agents={agents}
                result={lastResult}
                onChange={(s) => edit({ ...draft, steps: draft.steps.map((x) => (x.id === selectedStep.id ? s : x)) })}
                onRename={(to) => {
                  if (!reStep.test(to) || to === 'end') return '要以字母开头，只能用字母、数字、- 和 _，且不能叫 end'
                  if (draft.steps.some((s) => s.id === to)) return '已经有这个 ID 的节点了'
                  edit(renameStep(draft, selectedStep.id, to))
                  setSelection({ kind: 'node', id: to })
                  return null
                }}
                onDelete={() => {
                  edit(removeStep(draft, selectedStep.id))
                  setSelection(null)
                }}
              />
            ) : (
              <FlowInspector def={draft} readOnly={readOnly} tools={tools} onChange={(d) => edit(d)} />
            )}
          </aside>
        </div>
      )}

      {tab === 'runs' && (
        <RunsTab
          id={id}
          refresh={refresh}
          onOpen={(r) => {
            api.get<WorkflowRun>(`/api/workflow-runs/${r.id}`).then(
              (full) => {
                if (full.test && full.definition) {
                  if (dirty && !confirm('有未保存的修改，打开试运行时的草稿会丢失这些修改。继续？')) return
                  setDraftRaw(normalize({ ...full.definition, id }))
                  setViewing(-1)
                }
                setRun(full)
                setTab('design')
                setPanel('run')
              },
              (e) => toast((e as Error).message, 'error'),
            )
          }}
        />
      )}
      {tab === 'versions' && (
        <VersionsTab
          def={saved}
          canEdit={canEdit}
          refresh={refresh}
          onLoad={(d) => {
            if (dirty && !confirm('有未保存的修改，打开旧版本会丢失这些修改。继续？')) return
            setDraftRaw(normalize({ ...d, id }))
            setViewing(d.version ?? 0)
            setSelection(null)
            setTab('design')
          }}
          onRestored={(d) => {
            setSaved(d)
            setDraftRaw(normalize(d))
            setViewing(null)
            onSaved(id)
          }}
        />
      )}
      {tab === 'triggers' && (
        <div className="wf-triggers">
          <TriggersTab
            def={saved}
            draft={draft}
            canEdit={canEdit && viewing === null}
            isAdmin={isAdmin}
            jobs={jobs}
            onChange={(d) => edit(d)}
            onWebhookChanged={(on) => {
              setSaved({ ...saved, webhook: on })
              onSaved(id)
            }}
          />
          {dirty && canEdit && (
            <div className="row end">
              <button className="primary" onClick={save} disabled={saving}>{saving ? <Spinner /> : null} 保存设置</button>
            </div>
          )}
        </div>
      )}

      {yaml !== null && <YamlDialog text={yaml} canImport={canEdit} onImport={importYaml} onClose={() => setYaml(null)} name={id} />}
    </div>
  )
}

function YamlDialog({ text, name, canImport, onImport, onClose }: { text: string; name: string; canImport: boolean; onImport: (t: string) => void; onClose: () => void }) {
  const importing = text === ''
  const [value, setValue] = useState(text)
  const toast = useToast()
  return (
    <div className="modal-mask" onClick={onClose}>
      <div className="modal wide" role="dialog" aria-modal="true" aria-label={importing ? '导入 YAML' : '导出 YAML'} onClick={(e) => e.stopPropagation()}>
        <h3>{importing ? '导入 YAML' : '导出 YAML'}</h3>
        {importing && <p className="muted small">粘贴流程的 YAML，会替换编辑器里的内容；保存后才生效。</p>}
        <textarea className="mono" rows={18} spellCheck={false} value={value} onChange={(e) => setValue(e.target.value)} readOnly={!importing} aria-label="YAML" />
        <div className="row end">
          <button onClick={onClose}>关闭</button>
          {importing ? (
            canImport && <button className="primary" onClick={() => onImport(value)} disabled={!value.trim()}>导入</button>
          ) : (
            <>
              <button onClick={() => navigator.clipboard?.writeText(value).then(() => toast('已复制'))}><Icon name="copy" size={14} /> 复制</button>
              <button
                className="primary"
                onClick={() => {
                  const a = document.createElement('a')
                  a.href = URL.createObjectURL(new Blob([value], { type: 'text/yaml' }))
                  a.download = `${name}.yaml`
                  a.click()
                  URL.revokeObjectURL(a.href)
                }}
              >
                <Icon name="download" size={14} /> 下载
              </button>
            </>
          )}
        </div>
      </div>
    </div>
  )
}
