import { useEffect, useState } from 'react'
import { api, atLeast, type EvalSet, type KBConfigView, type PromptTemplate } from '../api'
import { useSession } from '../session'
import FeedbackPanel from './eval/Feedback'
import HistoryPanel from './eval/History'
import { ChunkingRun, PromptRun, RetrievalRun } from './eval/Runs'
import { Icon } from '../ui'

const TABS = [
  ['prompt', '提示词调优'],
  ['retrieval', '检索方式'],
  ['chunking', '切分策略'],
  ['history', '实验记录'],
  ['feedback', '待补评测'],
] as const
type Tab = (typeof TABS)[number][0]

export default function EvalPage() {
  const role = useSession().role
  const canRun = atLeast(role, 'member')
  const [tab, setTab] = useState<Tab>('prompt')
  const [sets, setSets] = useState<EvalSet[]>([])
  const [versions, setVersions] = useState<string[] | null>(null)
  const [cfg, setCfg] = useState<KBConfigView | null>(null)

  const loadSets = () => api.get<EvalSet[]>('/api/eval/sets').then(setSets)
  useEffect(() => {
    loadSets()
    api.get<KBConfigView>('/api/kb/config').then(setCfg)
    api.get<PromptTemplate[]>('/api/prompts').then((l) => {
      const a = l.find((t) => t.id === 'assistant')
      setVersions(a?.versions.map((v) => v.version) ?? [])
    })
  }, [])

  return (
    <div className="page">
      <header className="page-head">
        <div className="page-title">
          <span className="page-icon"><Icon name="eval" size={18} /></span>
          <div>
            <h2>评测与调优</h2>
            <p className="muted">
              用评测集给提示词版本、检索方式和切分策略打分，每次结果都存进实验记录，用数据决定改动是否上线。
              {!canRun && ' 只读成员可以查看实验记录，不能发起评测。'}
            </p>
          </div>
        </div>
      </header>
      <div className="tabs">
        {TABS.map(([k, name]) => (
          <button key={k} className={tab === k ? 'active' : ''} onClick={() => setTab(k)}>{name}</button>
        ))}
      </div>
      {tab === 'prompt' && versions && <PromptRun sets={sets} versions={versions} canRun={canRun} />}
      {tab === 'retrieval' && <RetrievalRun sets={sets} cfg={cfg} canRun={canRun} />}
      {tab === 'chunking' && <ChunkingRun sets={sets} cfg={cfg} canRun={canRun} />}
      {tab === 'history' && <HistoryPanel canDelete={atLeast(role, 'admin')} />}
      {tab === 'feedback' && <FeedbackPanel canEdit={canRun} onChange={loadSets} />}
    </div>
  )
}
