// 右侧的配置面板：选中节点时编辑节点，没选中时编辑流程本身（名称、输入、结果）。
import { useEffect, useState } from 'react'
import { api, type NotifyChannel, type AgentProfile, type DebugResult, type StepResult, type ToolInfo, type WorkflowDef, type WorkflowInput, type WorkflowStep } from '../../api'
import { Icon, Spinner } from '../../ui'
import { Field, JSONField, KVEditor, show, TextRef } from './fields'
import { LOOP_BODY_TYPES, meta, NODE_TYPES, refsFor, serialize } from './model'

interface Common {
  def: WorkflowDef
  readOnly: boolean
  tools: ToolInfo[]
  agents: AgentProfile[]
}

const strMap = (v: Record<string, unknown> | undefined) => Object.fromEntries(Object.entries(v ?? {}).map(([k, x]) => [k, typeof x === 'string' ? x : JSON.stringify(x)]))

/** 只编辑某个节点本身的字段（循环体也用它）。 */
function StepFields({ s, set, refs, readOnly, tools, agents }: { s: WorkflowStep; set: (p: Partial<WorkflowStep>) => void; refs: string[] } & Omit<Common, 'def'>) {
  const ro = readOnly
  switch (s.type) {
    case 'llm':
      return (
        <>
          <Field label="提示词" hint="可填提示词管理里的模板 ID（如 ticket-classify），或直接写自然语言指令">
            <TextRef multiline rows={7} value={s.prompt ?? ''} onChange={(v) => set({ prompt: v })} refs={refs} readOnly={ro} label="提示词" placeholder="例如：根据 {{steps.fetch.body}} 写一段 100 字以内的总结" />
          </Field>
          <Field label="提示词版本（可选）" hint="引用提示词模板时生效；留空默认使用当前激活版本">
            <input value={s.promptVersion ?? ''} placeholder="留空表示跟随当前激活版本，如 v2" readOnly={ro} onChange={(e) => set({ promptVersion: e.target.value.trim() || undefined })} />
          </Field>
          <label className="check">
            <input type="checkbox" checked={!!s.json} disabled={ro} onChange={(e) => set({ json: e.target.checked })} /> 把回答解析成 JSON（后面的步骤可以按字段引用，解析失败自动自修复一次）
          </label>
        </>
      )
    case 'retrieve':
      return (
        <>
          <Field label="检索内容">
            <TextRef value={s.query ?? ''} onChange={(v) => set({ query: v })} refs={refs} readOnly={ro} label="检索内容" placeholder="例如：{{inputs.question}}" />
          </Field>
          <div className="wf-row">
            <Field label="返回条数">
              <input type="number" min={1} max={20} value={s.topK ?? 4} readOnly={ro} onChange={(e) => set({ topK: Number(e.target.value) || undefined })} />
            </Field>
            <Field label="上下文窗口">
              <select value={s.contextWindow ?? 0} disabled={ro} onChange={(e) => set({ contextWindow: Number(e.target.value) || undefined })}>
                <option value={0}>跟随知识库默认</option>
                <option value={1}>前后各 1 块</option>
                <option value={2}>前后各 2 块</option>
              </select>
            </Field>
          </div>
          <Field label="限定知识分类（可选）" hint="逗号分隔，例如 ops 或 product, finance；留空检索整个知识库">
            <input
              value={(s.topics ?? []).join(', ')}
              placeholder="例如：ops, finance"
              readOnly={ro}
              onChange={(e) => {
                const xs = e.target.value.split(/[,，]/).map((x) => x.trim()).filter(Boolean)
                set({ topics: xs.length ? xs : undefined })
              }}
            />
          </Field>
          <Field label="查询改写">
            <select value={s.rewrite ?? ''} disabled={ro} onChange={(e) => set({ rewrite: e.target.value || undefined })}>
              <option value="">跟随知识库默认</option>
              <option value="none">不改写</option>
              <option value="rules">规则扩展（口语同义词）</option>
              <option value="llm">模型改写</option>
            </select>
          </Field>
        </>
      )
    case 'agent':
      return (
        <>
          <Field label="智能体">
            <select value={s.agent ?? ''} disabled={ro} onChange={(e) => set({ agent: e.target.value })}>
              <option value="">默认智能体</option>
              {agents.map((a) => (
                <option key={a.id} value={a.id}>{a.name}</option>
              ))}
            </select>
          </Field>
          <Field label="问题" hint="智能体在流程里只能做只读操作，需要修改数据请用工具节点并审批">
            <TextRef multiline value={s.question ?? ''} onChange={(v) => set({ question: v })} refs={refs} readOnly={ro} label="问题" />
          </Field>
        </>
      )
    case 'tool': {
      const t = tools.find((x) => x.name === s.tool)
      return (
        <>
          <Field label="工具" hint={t?.description}>
            <select value={s.tool ?? ''} disabled={ro} onChange={(e) => set({ tool: e.target.value })}>
              <option value="">选择工具…</option>
              {Object.entries(groupBy(tools, (x) => x.connector || '内置')).map(([g, list]) => (
                <optgroup key={g} label={g}>
                  {list.map((x) => (
                    <option key={x.name} value={x.name}>
                      {x.name}{x.risk !== 'read' ? '（会修改数据）' : ''}
                    </option>
                  ))}
                </optgroup>
              ))}
            </select>
          </Field>
          <Field label="参数" hint="值里可以用 {{inputs.x}}、{{steps.x.y}}">
            <KVEditor value={strMap(s.args)} onChange={(v) => set({ args: v })} keyHint="参数名" valueHint="参数值" readOnly={ro} />
          </Field>
          {t && t.risk !== 'read' && (
            <label className="check">
              <input type="checkbox" checked={!!s.autoApprove} disabled={ro} onChange={(e) => set({ autoApprove: e.target.checked })} /> 不用审批，直接执行（谨慎）
            </label>
          )}
        </>
      )
    }
    case 'http': {
      const write = !['GET', 'HEAD', ''].includes((s.method ?? 'GET').toUpperCase())
      return (
        <>
          <div className="wf-row">
            <Field label="方法">
              <select value={(s.method ?? 'GET').toUpperCase()} disabled={ro} onChange={(e) => set({ method: e.target.value })}>
                {['GET', 'POST', 'PUT', 'PATCH', 'DELETE', 'HEAD'].map((m) => <option key={m}>{m}</option>)}
              </select>
            </Field>
            <Field label="超时（秒）">
              <input type="number" min={0} max={120} value={s.timeout ?? ''} placeholder="15" readOnly={ro} onChange={(e) => set({ timeout: Number(e.target.value) || undefined })} />
            </Field>
          </div>
          <Field label="地址">
            <TextRef value={s.url ?? ''} onChange={(v) => set({ url: v })} refs={refs} readOnly={ro} label="地址" placeholder="https://api.example.com/orders?id={{inputs.id}}" mono />
          </Field>
          <Field label="请求头" hint="鉴权类的请求头不会出现在运行记录里">
            <KVEditor value={s.headers ?? {}} onChange={(v) => set({ headers: v })} keyHint="名称" valueHint="值" readOnly={ro} />
          </Field>
          {write && (
            <Field label="请求体" hint="JSON 或普通文本">
              <JSONField value={s.body} onChange={(v) => set({ body: v })} readOnly={ro} label="请求体" allowText />
            </Field>
          )}
          {write && (
            <label className="check">
              <input type="checkbox" checked={!!s.autoApprove} disabled={ro} onChange={(e) => set({ autoApprove: e.target.checked })} /> 不用审批，直接发送（默认会先等人工审批）
            </label>
          )}
        </>
      )
    }
    case 'code':
      return (
        <Field label="JavaScript" hint="可以读 inputs、steps（前面步骤的结果）和循环里的 item、index；用 return 返回结果。最长运行 2 秒，不能访问网络和文件。">
          <TextRef multiline mono rows={9} value={s.code ?? ''} onChange={(v) => set({ code: v })} refs={[]} readOnly={ro} label="代码" />
        </Field>
      )
    case 'set':
      return (
        <Field label="变量" hint="后面的步骤用 {{steps.本步骤.变量名}} 引用">
          <KVEditor value={strMap(s.vars)} onChange={(v) => set({ vars: v })} keyHint="变量名" valueHint="值或 {{引用}}" readOnly={ro} />
        </Field>
      )
    case 'condition':
      return (
        <>
          <Field label="条件" hint="比较两边的值：>、>=、<、<=、==、!=、contains；也可以直接写一个值，非空且不是 false 或 0 就算成立">
            <TextRef value={s.if ?? ''} onChange={(v) => set({ if: v })} refs={refs} readOnly={ro} label="条件" placeholder="{{steps.score.value}} >= 80" mono />
          </Field>
          <p className="muted small">从节点下方的「是」「否」圆点拉线，连到满足和不满足时要走的步骤。没连线的一边会结束流程。</p>
        </>
      )
    case 'notify':
      return <NotifyFields s={s} set={set} refs={refs} readOnly={ro} />
    case 'approval':
      return (
        <Field label="审批说明" hint="审批的人会看到这句话">
          <TextRef multiline value={s.message ?? ''} onChange={(v) => set({ message: v })} refs={refs} readOnly={ro} label="审批说明" />
        </Field>
      )
    case 'end':
      return (
        <Field label="流程结果" hint="留空时用流程设置里的结果">
          <TextRef multiline value={s.output ?? ''} onChange={(v) => set({ output: v })} refs={refs} readOnly={ro} label="流程结果" />
        </Field>
      )
    case 'loop': {
      const body = s.do ?? { id: `${s.id}_do`, type: 'code', code: 'return item' }
      return (
        <>
          <Field label="要遍历的列表" hint="数组、JSON 字符串或多行文本都可以，最多 200 项">
            <TextRef value={s.items ?? ''} onChange={(v) => set({ items: v })} refs={refs} readOnly={ro} label="要遍历的列表" placeholder="{{steps.fetch.body.items}}" mono />
          </Field>
          <Field label="最多处理几项">
            <input type="number" min={1} max={200} value={s.maxItems ?? ''} placeholder="50" readOnly={ro} onChange={(e) => set({ maxItems: Number(e.target.value) || undefined })} />
          </Field>
          <div className="wf-subcard">
            <div className="wf-subcard-head">
              <span>每一项运行</span>
              <select
                value={body.type}
                disabled={ro}
                aria-label="循环体类型"
                onChange={(e) => set({ do: { id: body.id || `${s.id}_do`, ...NODE_TYPES[e.target.value].make() } })}
              >
                {LOOP_BODY_TYPES.map((t) => <option key={t} value={t}>{meta(t).label}</option>)}
              </select>
            </div>
            <StepFields s={body} set={(p) => set({ do: { ...body, ...p } })} refs={['item', 'index', ...refs]} readOnly={ro} tools={tools} agents={agents} />
          </div>
        </>
      )
    }
  }
  return null
}

export function NodeInspector({
  def,
  step,
  readOnly,
  tools,
  agents,
  result,
  onChange,
  onRename,
  onDelete,
}: Common & {
  step: WorkflowStep
  result?: StepResult
  onChange: (s: WorkflowStep) => void
  onRename: (to: string) => string | null
  onDelete: () => void
}) {
  const m = meta(step.type)
  const refs = refsFor(def, step.id)
  const set = (p: Partial<WorkflowStep>) => onChange({ ...step, ...p })
  const [idDraft, setIdDraft] = useState<string | null>(null)
  const [idErr, setIdErr] = useState('')

  return (
    <div className="wf-inspector-body">
      <div className="wf-inspector-head">
        <span className={`wf-node-icon tone-${m.tone}`}><Icon name={m.icon} size={14} /></span>
        <div>
          <b>{m.label}</b>
          <small className="muted">{m.desc}</small>
        </div>
      </div>
      <Field label="名称">
        <input value={step.name ?? ''} placeholder={step.id} readOnly={readOnly} onChange={(e) => set({ name: e.target.value })} />
      </Field>
      <Field label="步骤 ID" hint={idErr ? <span className="error">{idErr}</span> : `其他步骤用 {{steps.${step.id}}} 引用它的结果`}>
        <input
          className="mono"
          value={idDraft ?? step.id}
          readOnly={readOnly}
          onChange={(e) => setIdDraft(e.target.value)}
          onBlur={() => {
            if (idDraft === null || idDraft === step.id) return setIdDraft(null)
            const err = onRename(idDraft)
            setIdErr(err ?? '')
            if (!err) setIdDraft(null)
          }}
          onKeyDown={(e) => e.key === 'Enter' && (e.target as HTMLInputElement).blur()}
        />
      </Field>
      <StepFields s={step} set={set} refs={refs} readOnly={readOnly} tools={tools} agents={agents} />
      {step.type !== 'condition' && step.type !== 'end' && step.type !== 'approval' && (
        <label className="check">
          <input type="checkbox" checked={!!step.continueOnError} disabled={readOnly} onChange={(e) => set({ continueOnError: e.target.checked })} /> 这一步失败时继续往下走
        </label>
      )}

      {!readOnly && <DebugBox def={def} step={step} />}

      {result && (
        <div className="wf-result">
          <div className="row between">
            <b>上次运行</b>
            <span className={`status ${result.status}`}>{result.status === 'succeeded' ? '成功' : result.status === 'failed' ? '失败' : result.status}</span>
          </div>
          <small className="muted">{result.durationMs} ms</small>
          {result.input !== undefined && (<><h5>输入</h5><pre>{show(result.input).slice(0, 3000)}</pre></>)}
          {result.output !== undefined && (<><h5>输出</h5><pre>{show(result.output).slice(0, 3000)}</pre></>)}
          {result.error && <pre className="error">{result.error}</pre>}
        </div>
      )}

      {!readOnly && (
        <button className="danger wf-delete" onClick={onDelete}>
          <Icon name="trash" size={14} /> 删除这个节点
        </button>
      )}
    </div>
  )
}

/** 单步调试：给出前面步骤的模拟结果，只运行这一个节点。 */
function DebugBox({ def, step }: { def: WorkflowDef; step: WorkflowStep }) {
  const [open, setOpen] = useState(false)
  const [mock, setMock] = useState<unknown>(() => {
    const prev = refsFor(def, step.id).filter((r) => r.startsWith('steps.')).map((r) => r.slice(6))
    return Object.fromEntries(prev.map((id) => [id, {}]))
  })
  const [inputs, setInputs] = useState<Record<string, string>>(() => Object.fromEntries((def.inputs ?? []).map((i) => [i.name, i.default ?? ''])))
  const [res, setRes] = useState<DebugResult | null>(null)
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)
  const run = async () => {
    setBusy(true)
    setErr('')
    try {
      setRes(await api.post<DebugResult>('/api/workflows/debug-step', { definition: serialize(def), step: step.id, inputs, context: mock ?? {} }))
    } catch (e) {
      setErr((e as Error).message)
      setRes(null)
    } finally {
      setBusy(false)
    }
  }
  return (
    <div className="wf-subcard">
      <button type="button" className="wf-subcard-head link" onClick={() => setOpen(!open)} aria-expanded={open}>
        <span><Icon name="play" size={12} /> 单独调试这个节点</span>
        <small className="muted">{open ? '收起' : '展开'}</small>
      </button>
      {open && (
        <>
          {(def.inputs ?? []).length > 0 && (
            <Field label="流程输入">
              <KVEditor value={inputs} onChange={setInputs} keyHint="输入名" valueHint="值" />
            </Field>
          )}
          <Field label="前面步骤的模拟结果" hint="步骤 ID → 结果（JSON）。会修改数据的操作只预览，不会真的执行。">
            <JSONField value={mock} onChange={setMock} rows={5} label="前面步骤的模拟结果" />
          </Field>
          <button className="primary" onClick={run} disabled={busy}>
            {busy ? <Spinner /> : <Icon name="play" size={14} />} 运行这个节点
          </button>
          {err && <p className="error">{err}</p>}
          {res && (
            <div className="wf-result">
              <div className="row between">
                <b>调试结果</b>
                <span className={`status ${res.status}`}>{res.status === 'succeeded' ? '成功' : res.status === 'failed' ? '失败' : res.status === 'skipped' ? '只预览' : res.status}</span>
              </div>
              {res.note && <p className="notice small">{res.note}</p>}
              {res.next !== undefined && <p className="small">会走到：<code>{res.next || '结束'}</code></p>}
              {res.input !== undefined && (<><h5>输入</h5><pre>{show(res.input).slice(0, 3000)}</pre></>)}
              {res.output !== undefined && (<><h5>输出</h5><pre>{show(res.output).slice(0, 3000)}</pre></>)}
              {res.error && <pre className="error">{res.error}</pre>}
            </div>
          )}
        </>
      )}
    </div>
  )
}

/** 没选中节点时：流程的基本信息、事件联动触发、输入参数、最终结果。 */
export function FlowInspector({ def, readOnly, tools = [], onChange }: { def: WorkflowDef; readOnly: boolean; tools?: ToolInfo[]; onChange: (d: WorkflowDef) => void }) {
  const set = (p: Partial<WorkflowDef>) => onChange({ ...def, ...p })
  const inputs = def.inputs ?? []
  const setInput = (i: number, p: Partial<WorkflowInput>) => set({ inputs: inputs.map((x, j) => (j === i ? { ...x, ...p } : x)) })
  return (
    <div className="wf-inspector-body">
      <div className="wf-inspector-head">
        <span className="wf-node-icon tone-green"><Icon name="settings" size={14} /></span>
        <div>
          <b>流程设置</b>
          <small className="muted">点画布上的节点可以编辑节点</small>
        </div>
      </div>
      <Field label="名称">
        <input value={def.name} readOnly={readOnly} onChange={(e) => set({ name: e.target.value })} />
      </Field>
      <Field label="说明">
        <textarea rows={2} value={def.description ?? ''} readOnly={readOnly} onChange={(e) => set({ description: e.target.value })} />
      </Field>
      <Field label="分类">
        <input value={def.category ?? ''} placeholder="例如：客服、运维、销售" readOnly={readOnly} onChange={(e) => set({ category: e.target.value })} />
      </Field>
      <Field label="工具事件联动（可选）" hint="选定工具成功执行后自动触发本流程（例如 biz_ticket_create 创建工单后自动分派），实现智能体→工作流业务闭环">
        <select
          value={def.onTool ?? ''}
          disabled={readOnly}
          onChange={(e) => {
            const v = e.target.value || undefined
            set({ onTool: v, onToolInputs: v ? (def.onToolInputs ?? {}) : undefined })
          }}
        >
          <option value="">不自动联动</option>
          {tools.map((t) => (
            <option key={t.name} value={t.name}>{t.name}{t.description ? ` · ${t.description.slice(0, 24)}` : ''}</option>
          ))}
          {def.onTool && !tools.some((t) => t.name === def.onTool) && <option value={def.onTool}>{def.onTool}</option>}
        </select>
      </Field>
      {def.onTool && (
        <Field label="联动入参映射" hint="把工具返回值映射到工作流输入，支持 {{tool.result.id}}、{{tool.args.title}}">
          <KVEditor value={def.onToolInputs ?? {}} onChange={(v) => set({ onToolInputs: v })} keyHint="工作流输入名" valueHint="{{tool.result.id}}" readOnly={readOnly} />
        </Field>
      )}
      <div className="wf-field">
        <span className="wf-field-label">输入参数</span>
        {inputs.length === 0 && <small className="muted">运行时不需要填写任何内容</small>}
        {inputs.map((x, i) => (
          <div key={i} className="wf-input-row">
            <input className="mono" value={x.name} placeholder="参数名" aria-label="参数名" readOnly={readOnly} onChange={(e) => setInput(i, { name: e.target.value.trim() })} />
            <input value={x.description ?? ''} placeholder="说明" aria-label="参数说明" readOnly={readOnly} onChange={(e) => setInput(i, { description: e.target.value })} />
            <input value={x.default ?? ''} placeholder="默认值" aria-label="默认值" readOnly={readOnly} onChange={(e) => setInput(i, { default: e.target.value || undefined })} />
            <label className="check small" title="必填">
              <input type="checkbox" checked={!!x.required} disabled={readOnly} onChange={(e) => setInput(i, { required: e.target.checked })} /> 必填
            </label>
            {!readOnly && (
              <button className="icon-btn" aria-label="删除参数" onClick={() => set({ inputs: inputs.filter((_, j) => j !== i) })}>
                <Icon name="trash" size={14} />
              </button>
            )}
          </div>
        ))}
        {!readOnly && (
          <button className="link small" onClick={() => set({ inputs: [...inputs, { name: `input${inputs.length + 1}`, description: '', required: false }] })}>
            <Icon name="plus" size={12} /> 添加输入参数
          </button>
        )}
      </div>
      <Field label="流程结果" hint="流程跑完后给出的结果；没有结束节点时用这里">
        <TextRef multiline value={def.output ?? ''} onChange={(v) => set({ output: v })} refs={refsFor(def, null)} readOnly={readOnly} label="流程结果" />
      </Field>
    </div>
  )
}

function groupBy<T>(xs: T[], key: (x: T) => string): Record<string, T[]> {
  const out: Record<string, T[]> = {}
  for (const x of xs) (out[key(x)] ??= []).push(x)
  return out
}

/** 「发送通知」节点：选渠道、写标题和正文。渠道由空间管理员在「成员」页配置。 */
function NotifyFields({ s, set, refs, readOnly }: { s: WorkflowStep; set: (p: Partial<WorkflowStep>) => void; refs: string[]; readOnly: boolean }) {
  const [channels, setChannels] = useState<NotifyChannel[] | null>(null)
  useEffect(() => {
    api.get<{ channels: NotifyChannel[] }>('/api/notify/channels').then((r) => setChannels(r.channels ?? []), () => setChannels([]))
  }, [])
  const missing = !!s.channel && channels !== null && !channels.some((c) => c.id === s.channel)
  return (
    <>
      <Field label="发到" hint={channels?.length === 0 ? '还没有通知渠道，请空间管理员到「成员」页的「消息通知」里添加' : undefined}>
        <select value={s.channel ?? ''} disabled={readOnly} onChange={(e) => set({ channel: e.target.value })}>
          <option value="">选择通知渠道</option>
          {(channels ?? []).map((c) => (
            <option key={c.id} value={c.id}>{c.name}{c.enabled ? '' : '（已停用）'}</option>
          ))}
          {missing && <option value={s.channel}>{s.channel}（渠道不存在）</option>}
        </select>
      </Field>
      <Field label="标题" hint="留空时用流程名称">
        <TextRef value={s.title ?? ''} onChange={(v) => set({ title: v })} refs={refs} readOnly={readOnly} label="标题" placeholder="例如：{{today}} 运维日报" />
      </Field>
      <Field label="内容" hint="支持 Markdown；可以插入前面步骤的结果，过长会自动截断">
        <TextRef multiline rows={6} value={s.message ?? ''} onChange={(v) => set({ message: v })} refs={refs} readOnly={readOnly} label="内容" placeholder="{{steps.report}}" />
      </Field>
    </>
  )
}
