# Dapeng Agent · 企业智能体平台

基于大模型的企业内部 AI 应用与业务智能体平台：**提示词工程、RAG 知识库、工具调用、工作流编排、业务系统对接、自动化、评测调优、运行监控**，一套 Go 服务 + React 前端全部覆盖。

思路来自 [Server-Planel](https://github.com/wangzhipen/Server-Planel) 运维面板内置的 AI 助手（多模型接入、工具风险分级、工作流、提示词模板、回放评测），在此基础上抽出来做成一个独立、通用的企业智能体项目，并补上了 RAG、业务系统连接器和量化评测。

> 不配置任何密钥也能跑：默认进入**演示模式**（规则驱动的 Mock 模型 + 本地哈希向量 + 内置模拟业务系统），所有功能、测试和评测都能离线复现；填上 `LLM_API_KEY` 即切换到真实大模型。

> 每个功能验证到了哪一步（哪些在真实数据库上跑过、哪些只在模拟环境测过），见 [`docs/status.md`](docs/status.md)。

## 功能与岗位要求对照

| 要求 | 本项目的实现 | 代码位置 |
|---|---|---|
| 基于大模型开发内部 AI 应用、业务智能体 | 3 个业务智能体：企业服务台、运维助手、订单助手；每个智能体 = 系统提示词 + 允许的工具集，配置在 `agents.yaml` | `internal/agent` |
| 提示词工程 | 提示词模板 + 版本管理（`{{变量}}`、缺变量报错、新版本先评测再生效），结构化输出（JSON 模式），few-shot 版本对比 | `prompts/`、`internal/prompt` |
| RAG 知识库 | Markdown 按标题层级切块（带重叠）→ 向量化 → 向量检索 + BM25 关键词检索，RRF 融合；回答带 `[n]` 引用；资料不足时拒答；检索内容按“资料而非指令”处理，防提示词注入；内存或 PostgreSQL + pgvector（HNSW）两种存储 | `internal/rag` |
| 工作流编排 | 可视化编辑器 + YAML；节点：工具、检索、大模型、子智能体、HTTP、代码、变量、循环、条件、审批、结束；试运行、单步调试、版本、模板、定时、独立 Webhook（[说明](docs/workflows.md)） | `workflows/`、`internal/workflow` |
| 工具调用 | OpenAI Function Calling（流式解析工具调用增量），参数按 JSON Schema 校验，工具分只读 / 写 / 高危三级，写和高危操作执行前弹确认卡片 | `internal/tools`、`internal/llm` |
| 对接业务系统 | 声明式 HTTP 连接器（`connectors.yaml` 写接口就能变成工具，含鉴权头、参数映射、字段裁剪）、只读 SQL 连接器、接入 Server-Planel 运维面板 API | `connectors.yaml`、`internal/tools` |
| 落地自动化工具 | 工单智能分派、每日运维日报（工作日 9:00 定时）、待付款订单跟进；支持定时 / Webhook / 手动触发 | `workflows/`、`internal/automation` |
| Prompt Engineering 调优 | 每个提示词版本留档并可逐行对比差异；同一评测集多版本对比，列出版本间“变好 / 变差”的题和没过的检查项；每次评测自动存进实验记录（操作人、模型、版本、说明、逐题结果），可回看、下载 Markdown 报告；CI 门禁防止改坏。手册见 [`docs/prompt-tuning.md`](docs/prompt-tuning.md) | `internal/prompt`、`internal/eval`、「评测调优」页 |
| RAG 原理，构建 / 调试知识库检索模块 | 三种切分策略（按标题、按句子、固定滑窗）可配置、可预览、可一键重建索引；混合检索 + 四种重排（不重排、本地规则、大模型打分、`/rerank` 重排模型）；检索调试页摊开每一步耗时和每个候选在各路的名次、命中词、落选原因；Recall@K / Hit@1 / MRR / 原文召回评测，检索方式和切分策略都能量化对比。手册见 [`docs/rag-debugging.md`](docs/rag-debugging.md) | `internal/rag`、`internal/eval`、「知识库」页 |
| 持续调优智能体效果 | 评测集 + 自动打分（工具选择、检索召回、关键词、引用、拒答、误拒），多版本提示词对比、检索策略对比（Recall@K / MRR），CI 质量门禁；线上链路追踪、延迟 / token / 好评率指标、👍👎 反馈 | `evals/`、`internal/eval`、`internal/trace` |
| LangChain / LlamaIndex 实际使用 | 独立 Python 服务 `agent-py`：LangChain `create_agent`（LangGraph）把平台的知识库检索和只读工具包装成 LangChain 工具；LlamaIndex `RetrieverQueryEngine` 可接 Go 的混合检索，也可用 LlamaIndex 自己切分（`SentenceSplitter` / `MarkdownNodeParser`）、向量化并持久化的本地索引；两种做法在同一评测集上量化对比。沿用平台的账号和权限，写操作仍需人工确认。说明见 [`docs/frameworks.md`](docs/frameworks.md) | `agent-py/`、「LangChain · LlamaIndex」页 |
| 跟进 AI 新技术 | 兼容任意 OpenAI 协议的模型（OpenAI、通义千问、DeepSeek、Ollama 本地模型等），向量模型可单独配置 | `internal/llm` |
| 输出内部提效方案 | 一份按“场景 → 方案 → 指标 → 落地步骤”写的提效方案 | [`docs/efficiency-plan.md`](docs/efficiency-plan.md) |

## 架构

```mermaid
flowchart LR
  subgraph 前端["Web 前端（React）"]
    UI1[智能体对话]
    UI2[知识库]
    UI3[提示词]
    UI4[工作流]
    UI5[评测调优]
    UI6[运行监控]
    UI7[LangChain · LlamaIndex]
  end

  subgraph 服务["Go 服务"]
    API[HTTP API / SSE 流式]
    AG[智能体运行时<br/>ReAct 循环 · 确认卡片]
    WF[工作流引擎<br/>条件 · 审批]
    SCH[自动化<br/>定时 · Webhook]
    PR[提示词仓库<br/>模板 · 版本]
    RAG[RAG<br/>切块 · 混合检索 · 引用]
    TL[工具注册表<br/>风险分级 · 参数校验]
    EV[评测<br/>版本对比 · 检索评测]
    TR[链路追踪与指标]
  end

  PY[agent-py（Python）<br/>LangChain 智能体 · LlamaIndex 问答]

  LLM[(大模型<br/>OpenAI 兼容)]
  VDB[(向量库<br/>内存 / pgvector)]
  BIZ[业务系统<br/>工单 · 订单 · 员工]
  PANEL[Server-Planel<br/>运维面板]
  DB[(业务数据库<br/>只读)]

  前端 --> API
  API --> AG & WF & EV & RAG & PR & TR
  SCH --> WF
  WF --> AG & TL & RAG & LLM
  AG --> LLM
  AG --> TL
  AG --> PR
  TL --> RAG --> VDB
  TL -- HTTP 连接器 --> BIZ
  TL -- HTTP 连接器 --> PANEL
  TL -- SQL 连接器 --> DB
  AG & WF --> TR
  EV --> AG
  API -- 转发调用者凭据 --> PY
  PY -- 检索 · 只读工具 --> API
  PY --> LLM
```

一次对话的过程：

```mermaid
sequenceDiagram
  participant U as 用户
  participant A as 智能体
  participant M as 大模型
  participant T as 工具
  U->>A: 提问
  A->>M: 系统提示词（指定版本）+ 历史 + 工具列表
  M-->>A: 调用 knowledge_search / biz_ticket_get …
  A->>T: 校验参数，按风险等级执行
  Note over A,T: 写操作：暂停并推送确认卡片，用户确认后继续
  T-->>A: 结果（检索资料统一编号，用于引用）
  A->>M: 工具结果
  M-->>A: 流式回答（带 [n] 引用）
  A-->>U: SSE 推送：工具步骤、引用、回答、token 与耗时
  A->>A: 记录完整链路，等待用户 👍/👎
```

## 快速开始

### 方式一：本地运行（演示模式，不需要任何密钥）

需要 Go 1.26+ 和 Node.js 20+。

```bash
cd web && npm ci && npm run build && cd ..
go run ./cmd/dapeng-agent serve
# 打开 http://127.0.0.1:8080
```

第一次启动会创建管理员账号 `admin@dapeng.local`，并在启动日志里打印一次随机初始密码（日志里搜“初始密码”），登录后需要先改密码。也可以提前设置 `ADMIN_EMAIL` / `ADMIN_PASSWORD` 指定管理员账号。

第一次启动还会把 `knowledge/` 下的示例文档导入知识库。可以直接试：

- 企业服务台：「出差去上海，住宿每晚最多报销多少？」→ 检索制度并带引用回答
- 企业服务台：「帮我创建工单：打印机卡纸」→ 弹出确认卡片，确认后写入工单系统
- 运维助手：「现在有哪些告警？」→ 调用面板接口
- 工作流页：运行「工单智能分派」，输入 `T-1003` → 高优先级，停在人工审批节点

### 方式二：Docker（带 PostgreSQL + pgvector）

```bash
cp .env.example .env   # 按需填写模型配置，建议填 ADMIN_EMAIL / ADMIN_PASSWORD
docker compose up -d --build
docker compose logs app | grep 初始密码   # 没设 ADMIN_PASSWORD 时，从这里拿管理员初始密码
# 打开 http://localhost:8080
```

### 方式三：用发布版部署（给客户交付推荐这种）

每个版本在 [Releases](https://github.com/wangzhipen/Dapeng-Agent/releases) 里提供：

- `docker-compose.yml` + `env.example`：直接拉取 `ghcr.io/wangzhipen/dapeng-agent` 和 `dapeng-agent-py` 镜像（amd64 / arm64），不需要源码和编译环境。
- Linux / macOS / Windows 的可执行文件压缩包，前端已内嵌，带配置文件和示例知识库，解压即可运行 `dapeng-agent serve`。
- `SHA256SUMS.txt` 校验和。

```bash
mkdir dapeng && cd dapeng
# 从 Release 页面下载 docker-compose.yml 和 env.example 到这个目录
cp env.example .env    # 至少填 ADMIN_PASSWORD；接真实大模型时填 LLM_BASE_URL / LLM_API_KEY / LLM_MODEL
docker compose up -d
```

使用说明见 [`docs/user-guide.md`](docs/user-guide.md)，每个版本的改动见 [`CHANGELOG.md`](CHANGELOG.md)，整体验收结果见 [`docs/acceptance.md`](docs/acceptance.md)。

compose 里还包含 LangChain / LlamaIndex 服务 `agent-py`（只在容器网络内可访问），打开「LangChain · LlamaIndex」页面即可使用，说明见 [`docs/frameworks.md`](docs/frameworks.md)。

上线前请看 [`docs/deploy.md`](docs/deploy.md)：HTTPS 反向代理、升级和数据库迁移、定时备份与恢复、Prometheus 监控和告警、限流、数据保留，以及上线检查清单。

使用 PostgreSQL 时，账号、工作空间、知识库、提示词版本、运行记录、工作流记录和审计日志，以及在界面里保存的模型和连接器配置（密钥加密后）全部存在数据库里。唯一放在数据目录里的是加密主密钥 secret.key；生产环境请用 SECRET_KEY 环境变量提供主密钥，这样应用容器本身不保存任何状态。

### 接入真实大模型

**推荐：在界面里配置。** 用平台管理员登录，打开「平台管理 → 模型」，选择服务商（OpenAI、DeepSeek、通义千问、Kimi、智谱、硅基流动、Ollama 或其他 OpenAI 兼容服务），填模型名和 API Key，先点「测试连接」，再点「保存」。对话模型保存后立即生效，不用重启；API Key 加密后存进数据库，页面上只显示尾号。

也可以用环境变量配置（界面里没有保存过配置时使用；界面里点「改回环境变量」可以回到这里的配置）：

```bash
LLM_BASE_URL=https://api.openai.com/v1
LLM_API_KEY=sk-...
LLM_MODEL=gpt-4o-mini
EMBED_MODEL=text-embedding-3-small
EMBED_DIM=1536
# 可选：重排模型（OpenAI 兼容的 /rerank 接口），地址和密钥不填时沿用对话模型的
RERANK_MODEL=BAAI/bge-reranker-v2-m3
RERANK_BASE_URL=https://api.siliconflow.cn/v1
RERANK_API_KEY=sk-...
```

| 服务 | LLM_BASE_URL | LLM_MODEL |
|---|---|---|
| OpenAI | `https://api.openai.com/v1` | `gpt-4o-mini` |
| 通义千问 | `https://dashscope.aliyuncs.com/compatible-mode/v1` | `qwen-plus` |
| DeepSeek | `https://api.deepseek.com/v1` | `deepseek-chat` |
| Ollama（本地） | `http://localhost:11434/v1` | `qwen2.5:7b` |

向量模型可以单独配置 `EMBED_BASE_URL` / `EMBED_API_KEY`（例如对话用 DeepSeek、向量用通义 `text-embedding-v3`）。向量模型改了要**重启服务**才生效；换向量模型后知识库会使用新的索引，需要重新导入文档。

### 加密主密钥（SECRET_KEY）

界面里保存的 API Key、连接器令牌用 AES-256-GCM 加密后存库，主密钥来自环境变量 `SECRET_KEY`：

```bash
go run ./cmd/dapeng-agent gen-key   # 生成一个，写进 .env 的 SECRET_KEY=
```

不设置时会在数据目录生成 `secret.key`（Docker 部署在 `appdata` 卷里）。**备份数据库时要同时备份主密钥**；主密钥丢了，已保存的密钥只能重新填写。启动时如果主密钥和保存配置时用的不一致，服务会直接报错退出，不会悄悄用错。

### 接入业务系统（连接器）

打开「平台管理 → 连接器」，可以：

- 查看每个连接器是否加载、有哪些接口，点「测试」确认地址和令牌可用；
- 停用或启用某个连接器（停用后智能体立即不能再调用它）；
- 点「添加连接器」，按示例写接口定义（YAML，格式与 `connectors.yaml` 相同）；地址和令牌写成 `${变量名}`，在下面的「变量」里填写，令牌勾选「加密保存」。

修改后立即生效，不用重启。界面添加的连接器只能引用界面里的变量，读不到服务器环境变量，避免把数据库地址之类的配置发到外部系统。`connectors.yaml` 由部署人员维护，可以引用环境变量；改了文件后在页面上点「重新加载」。

对话里调用 HTTP 连接器时，平台会用请求头告诉业务系统是谁在操作：`X-Dapeng-User`（邮箱）、`X-Dapeng-User-Name`（姓名，URL 编码）、`X-Dapeng-Workspace`（工作空间），业务系统可以用来记录报修人、操作人。这只是告知身份，鉴权仍然用连接器里配置的令牌。

### 接入 Server-Planel 运维面板

在面板里创建一个**只读** API 令牌（`spk_` 开头），然后：

```bash
PANEL_URL=https://你的面板地址
PANEL_TOKEN=spk_xxx
```

运维助手和「运维日报」工作流就会读取真实的主机、监控和告警数据。连接器只声明了只读接口。

### 命令行

```bash
go run ./cmd/dapeng-agent serve                          # 启动服务
go run ./cmd/dapeng-agent ingest ./docs-to-import         # 批量导入目录下的 Word / PDF / Markdown / TXT / HTML
go run ./cmd/dapeng-agent eval -versions v1,v2,v3         # 提示词版本对比评测
go run ./cmd/dapeng-agent eval -set colloquial            # 口语化问法评测集
go run ./cmd/dapeng-agent retrieval -set retrieval -k 3   # 检索方式对比（向量 / 关键词 / 混合 / 混合+重排）
go run ./cmd/dapeng-agent retrieval -set retrieval -chunking   # 同时对比切分策略
go run ./cmd/dapeng-agent workflow ticket-triage ticket_id=T-1001
go run ./cmd/dapeng-agent ingest -workspace ws_xxx ./docs # 导入到指定工作空间
go run ./cmd/dapeng-agent user list                       # 列出账号
go run ./cmd/dapeng-agent user create li@corp.com -workspace default -role member   # 建账号（打印临时密码）
go run ./cmd/dapeng-agent user reset-password admin@dapeng.local                    # 忘记管理员密码时重置
go run ./cmd/dapeng-agent migrate [-status]               # 执行（或查看）数据库迁移，启动时也会自动执行
go run ./cmd/dapeng-agent backup -out backup.jsonl.gz     # 备份数据库里的全部业务数据
go run ./cmd/dapeng-agent restore -in backup.jsonl.gz -yes   # 用备份覆盖数据库（先停服务）
go run ./cmd/dapeng-agent prune                           # 按 RETENTION_DAYS / AUDIT_RETENTION_DAYS 清理过期记录
```

使用本地文件存储（没配 `DATABASE_URL`）时，`user` 命令请在服务停止时执行，避免和运行中的服务同时写文件。

### 账号、角色与工作空间

- **登录**：邮箱 + 密码，浏览器用 HttpOnly Cookie 保持登录（默认 7 天）。同一邮箱和 IP 连续输错 5 次锁定 15 分钟。管理员代建的账号和重置过的密码，首次登录必须先改密码。
- **工作空间**：每个空间有独立的知识库、提示词生效版本、对话和工作流运行记录、审计日志，互相看不到。一个人可以在多个空间里，页面左上角切换。
- **角色**（每个空间单独设置）：

| 角色 | 能做什么 |
|---|---|
| 只读 | 对话、检索、查看知识库/提示词/工作流/运行记录/指标、给回答点赞点踩 |
| 成员 | 以上全部，加上：维护知识库、运行工作流和审批、确认智能体的写操作、运行评测 |
| 管理员 | 以上全部，加上：管理成员和角色、新增和发布提示词版本、查看本空间审计日志 |
| 平台管理员 | 管理所有账号和空间，在所有空间里都是管理员，查看平台级审计日志 |

- **审计日志**：登录、账号和成员变更、知识库增删、提示词发布、工作流运行和审批、写操作确认都会记录操作人、时间、对象、结果和 IP。
- **API Key**：在「账号设置」里创建，给脚本和其他系统用，权限和本人账号相同；请求头 `Authorization: Bearer dpk_...`，用 `X-Workspace: <空间ID>` 指定空间。只保存哈希，明文只显示一次。
- **系统令牌**：环境变量 `AUTH_TOKEN`（可选）用于 CI 和运维脚本，拥有平台管理员权限，不需要时留空。
- **Webhook**：`POST /api/hooks/<工作流ID>?workspace=<空间ID>`，用独立的 `HOOK_TOKEN`（请求头 `X-Hook-Token`），不填空间时在默认空间运行。

## 核心设计

### 1. 智能体与工具调用

- **ReAct 循环**：模型决定调用哪个工具 → 执行 → 结果写回对话 → 继续，直到给出回答或达到步数上限（默认 6 步）。
- **工具风险分级**（借鉴面板 AI 助手的 L1–L3）：`read` 直接执行；`write` 和 `danger` 执行前暂停运行、推送确认卡片，用户确认后从断点继续（示例里没有注册任何高危工具）。评测时写操作只演练不执行。
- **参数校验**：模型给的参数按 JSON Schema 检查必填项、类型和枚举，错误信息回传给模型让它自己修正。
- **超时与截断**：单个工具 30 秒超时；工具结果过长时截断，控制上下文长度。
- **按场景裁剪工具集**：每个智能体只看到自己需要的工具，减少误调用，也是权限边界。
- **对话记录**：每个人在每个工作空间的对话自动保存在服务端（PostgreSQL 或本地文件），换设备登录也能接着聊；支持按标题和内容搜索、改名、置顶、删除、导出 Markdown（含工具调用和引用来源）。每人每个空间最多保留 500 个对话，超出时删除最早的未置顶对话。

### 2. RAG 知识库

- **切块**：默认按 Markdown 标题层级切分，每块带上“文档 > 章节”标题路径，块间保留重叠，避免答案被切断；也可以换成按句子聚合或固定长度滑窗。每个空间单独配置，改完一键重建索引（用导入时保存的原文）。
- **混合检索**：向量检索（语义）+ BM25（关键词、编号、专有名词），用 RRF（Reciprocal Rank Fusion）融合排序；可切换为纯向量或纯关键词做对比。
- **重排**：融合后的前 N 条可以再重排：本地规则（问题词覆盖率 + 小节标题，不花钱）、大模型打分、或 OpenAI 兼容 `/rerank` 接口的重排模型；重排失败自动退回融合排序。
- **可调试**：「知识库 → 检索调试」显示每一步的耗时和每个候选在向量、BM25、融合、重排里的名次、命中词和落选原因。详见 [`docs/rag-debugging.md`](docs/rag-debugging.md)。
- **引用与拒答**：检索结果统一编号，提示词要求逐条引用 `[n]`；资料不足时明确说不知道，而不是编造。
- **防注入**：检索到的文本作为“资料”传给模型，并提示其中的指令一律不执行。
- **文档格式**：界面上传和命令行批量导入都支持 Word（.docx，保留标题层级、列表和表格）、PDF（文字版，自动接回被换行打断的句子）、Markdown、TXT（UTF-8 或 GBK）、HTML，单个文件不超过 20 MB。扫描件 PDF 和旧版 .doc 会给出明确提示（先做文字识别 / 另存为 .docx）。PDF 解析用 poppler 的 `pdftotext`，Docker 镜像已自带，直接运行二进制时需要先安装 `poppler-utils`。
- **增量导入**：按内容哈希判断是否变化，重复导入不会重复切块。
- **存储**：默认内存 + JSON 文件；设置 `DATABASE_URL` 后用 PostgreSQL + pgvector（HNSW 索引，余弦距离）。

### 3. 提示词工程

`prompts/assistant.yaml` 里有四个版本，用来演示“用数据迭代提示词”：

| 版本 | 写法 | 评测结果（演示模式） |
|---|---|---|
| v1 | 一句话角色设定 | 通过率 50%：不引用来源，没资料时也硬答 |
| v2 | 结构化规则：先检索、逐条引用、没资料就说不知道、写操作先确认 | 通过率 100% |
| v3 | v2 + few-shot 示例 | 通过率 100%，但平均多用约 8% token，没有采用 |
| v4（生效） | v2 + 用户要建工单时直接发起创建（仍需确认）、资料只缺一部分时照常回答 | 真实模型 25 题：v2 92% → v4 100%，工具选择 82% → 100% |

完整报告见 [`docs/eval-report.md`](docs/eval-report.md)。在 Web 的「提示词」页可以基于任意版本新建版本、和其它版本逐行对比，到「评测调优」页评测后再设为生效；完整流程见 [`docs/prompt-tuning.md`](docs/prompt-tuning.md)。

### 4. 工作流编排

```yaml
# workflows/ticket-triage.yaml（节选）
steps:
  - id: fetch
    type: tool
    tool: biz_ticket_get
    args: { id: "{{inputs.ticket_id}}" }
  - id: classify
    type: llm
    prompt: ticket-classify      # 结构化输出 {category, priority, summary}
    json: true
  - id: is_high
    type: condition
    if: "{{steps.classify.priority}} == high"
    then: confirm_high
    else: assign
  - id: confirm_high
    type: approval               # 高优先级先人工确认
  - id: assign
    type: tool
    tool: biz_ticket_update
    auto_approve: true           # 流程作者显式授权的例行写操作
```

没有写 `auto_approve` 的写操作会自动变成审批节点，流程停下来等人确认。

### 5. 评测与调优

- **评测集**（`evals/*.yaml`）：每条用例写期望的工具、应命中的文档、关键词、是否必须引用、是否应拒答。
- **自动打分**：工具选择准确率、检索召回率、关键词命中率、引用率、拒答正确率、不误拒率，加上延迟和 token。
- **对比**：多个提示词版本同一评测集横向对比，并列出版本间变好 / 变差的题；召回方式 × 重排方式自由组合的 Recall@K、Hit@1、MRR、原文召回对比；多套切分配置在临时索引上对比，不影响正式知识库。
- **实验记录**：每次评测自动保存，可回看当时的配置、分数和逐题结果，下载 Markdown 报告。
- **质量门禁**：CI 里跑评测，通过率低于阈值就失败，防止改坏提示词。
- **线上反馈**：每次运行记录完整链路（每一步的输入输出、耗时、token），用户 👍/👎 反馈进入指标，差评的问题可以补进评测集。

`evals/colloquial.yaml` 是一组口语化问法，问题和文档用词差异大。演示模式的本地哈希向量本质是字面匹配，这组会明显失分（纯向量 Recall@3 67%，混合检索 100%）——这正是要接入真实向量模型、并保留关键词检索做兜底的原因。

## 目录结构

```
cmd/dapeng-agent/     命令行入口：serve / ingest / eval / retrieval / workflow / user / migrate / backup / restore / prune
internal/
  agent/              智能体运行时（ReAct 循环、确认与恢复）
  llm/                OpenAI 兼容客户端（流式、工具调用、重试）、Mock 模型、本地向量
  rag/                切块、混合检索、内存与 pgvector 存储
  tools/              工具注册表、内置工具、HTTP / SQL 连接器
  prompt/             提示词模板与版本
  workflow/           工作流引擎
  automation/         定时调度
  eval/               评测与打分
  trace/              链路追踪与指标
  bizmock/            内置模拟业务系统（工单、订单、员工、运维面板）
  server/             HTTP API、SSE、登录与权限检查
  auth/               账号、会话、API Key、工作空间与角色
  audit/              审计日志
  store/              应用数据存储（PostgreSQL 或本地文件）和数据库迁移
  backup/             备份与恢复
  app/                配置与组装
web/                  React + Vite 前端
agents.yaml           智能体定义
connectors.yaml       业务系统连接器
prompts/              提示词模板
workflows/            工作流定义
knowledge/            示例知识库
evals/                评测集
agent-py/             Python 服务：LangChain 智能体、LlamaIndex 问答与本地索引、检索器对比
scripts/ci/           CI 用的运维冒烟测试（升级、限流、监控、备份恢复）
docs/                 使用手册、验收报告、评测报告、提效方案、完成情况、框架服务说明、部署与运维
deploy/               发布版的镜像部署文件（发布时填入版本号）
```

## 安全

- 仓库里没有任何密钥或真实服务器地址；`.env` 已加入 `.gitignore`。
- 界面里保存的 API Key 和令牌用 AES-256-GCM 加密存库，接口只返回尾号，审计日志只记“更换了密钥”，不记内容。
- 写操作和高危操作必须确认；SQL 连接器只允许 `SELECT`/`WITH`，在只读事务中执行，带超时和行数上限。
- HTTP 连接器只发送声明过的参数，路径参数做转义，不能拼出别的接口。
- 除健康检查 `/healthz`、`/readyz` 和登录接口外，所有 API 都需要登录（Cookie）或 API Key；权限按空间角色逐个接口检查，越权返回 403。
- 密码用 bcrypt 保存；登录令牌和 API Key 在库里只存 SHA-256 哈希。停用账号或重置密码后，该账号已有的登录立即失效。
- 用 Cookie 登录时，修改类请求必须带 `X-Dapeng-Client` 请求头，Cookie 设为 `SameSite=Lax`，防止跨站请求伪造；部署在 HTTPS 后面时设 `COOKIE_SECURE=true`。
- Webhook 使用独立的 `HOOK_TOKEN`；Prometheus 指标 `/metrics` 使用独立的 `METRICS_TOKEN`，不设置就不开放。
- 按账号限流（调用大模型的接口默认每分钟 30 次），按 IP 限制登录尝试，同一账号连续输错密码临时锁定。
- 检索内容和工具结果都按数据处理，不作为指令执行。
- Python 框架服务（agent-py）没有自己的账号，每个请求都用调用者在 Go 后端的凭据回调校验；它只能调用只读工具，设置 `PY_SERVICE_TOKEN` 后不能绕过 Go 直接访问。

## 开发

```bash
go vet ./... && go test -race ./...     # 后端测试（设置 TEST_DATABASE_URL 可同时测 pgvector）
cd web && npm run dev                     # 前端开发服务器，自动代理到 :8080
cd agent-py && pip install -r requirements-dev.txt && python -m pytest   # Python 框架服务测试
```
