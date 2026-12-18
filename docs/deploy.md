# 部署与运维

这份文档面向负责上线和日常维护的同事：怎么部署、怎么升级、怎么备份恢复、怎么监控，以及限流和数据保留怎么配。

## 1. 部署

### 环境要求

| 组件 | 要求 |
|---|---|
| 服务器 | 2 核 4 GB 起步（不含大模型；大模型走外部 API 或单独的推理机） |
| 数据库 | PostgreSQL 14+，装好 pgvector 0.5+（docker compose 自带 `pgvector/pgvector:pg16`） |
| 大模型 | 任意 OpenAI 兼容接口：OpenAI、通义千问、DeepSeek、Ollama 等 |
| 可选 | Python 3.13（单独部署 LangChain / LlamaIndex 服务时），Prometheus |

### docker compose（推荐）

```bash
git clone https://github.com/wangzhipen/Dapeng-Agent.git && cd Dapeng-Agent
cp .env.example .env
# 至少填这几项：
#   ADMIN_PASSWORD      管理员初始密码（不填会在日志里打印一个随机密码）
#   SECRET_KEY          dapeng-agent gen-key 生成，用来加密界面里保存的 API Key；丢了就解不开，务必另外保管
#   POSTGRES_PASSWORD   数据库密码
#   PY_SERVICE_TOKEN    openssl rand -hex 24，Go 后端和 Python 服务之间的令牌
#   LLM_BASE_URL / LLM_API_KEY / LLM_MODEL / EMBED_*   也可以启动后在“平台管理 → 模型”里配置
docker compose up -d
docker compose ps          # 三个服务都是 healthy / running
curl http://127.0.0.1:8080/readyz
```

默认只监听 `127.0.0.1:8080`，对外访问请放在 HTTPS 反向代理后面。

### 反向代理（Nginx 示例）

```nginx
server {
    listen 443 ssl http2;
    server_name agent.example.com;
    # ssl_certificate ... ;

    client_max_body_size 30m;            # 知识库上传
    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-Proto https;
        # 对话是 SSE 流式输出，关掉缓冲，并给长回答留够时间
        proxy_buffering off;
        proxy_read_timeout 300s;
    }
    location = /metrics { deny all; }    # 监控只给内网的 Prometheus
}
```

同时在 `.env` 里设置：

```bash
PUBLIC_URL=https://agent.example.com
COOKIE_SECURE=true     # 登录 Cookie 只走 HTTPS
TRUST_PROXY=true       # 用 X-Forwarded-For 识别真实 IP（审计日志、登录限流）
```

`TRUST_PROXY=true` 只能在服务前面确实有你自己的代理时打开，否则调用方可以伪造 IP。

### 单独部署（不用 Docker）

```bash
cd web && npm ci && npm run build && cd ..
go build -ldflags "-X github.com/wangzhipen/Dapeng-Agent/internal/app.Version=v1.0.0" -o dapeng-agent ./cmd/dapeng-agent
DATABASE_URL=postgres://... SECRET_KEY=... ADDR=0.0.0.0:8080 ./dapeng-agent serve
```

可以用 systemd 托管；`/healthz` 做存活检查，`/readyz` 做就绪检查。

## 2. 升级

数据库结构变更用带版本号的迁移管理，记录在 `schema_migrations` 表里：

- 服务启动时自动执行还没执行过的迁移；多个实例同时启动时用数据库锁保证只有一个在执行。
- 每个迁移在一个事务里执行，失败整体回滚，服务不会带着半截结构启动。
- 从没有迁移表的老版本升级时，第 1 版迁移和老版本建的表完全一致，只做记录、不改结构。

推荐的升级步骤：

```bash
docker compose exec app dapeng-agent backup -dir /app/data/backups   # 1. 先备份
git pull && docker compose build                                     # 2. 拉新版本
docker compose run --rm app migrate                                  # 3. 单独执行迁移，看清楚执行了哪些
docker compose up -d                                                 # 4. 重启
docker compose exec app dapeng-agent version
```

`dapeng-agent migrate -status` 只查看、不执行。平台管理员也可以在“平台管理 → 运维”里看到已执行的迁移。

CI 里每次提交都会用上一个版本建库、写数据，再用新版本升级并检查数据还在（见 `scripts/ci/ops-smoke.sh`）。

**换向量模型**：知识库的向量表按维度分开（`kb_chunks_1536`、`kb_chunks_1024`…）。换成不同维度的向量模型后会用一套新表，需要在“知识库”里重新导入文档；旧表的数据保留，换回原来的模型还能用。

## 3. 备份与恢复

备份文件是 gzip 压缩的 JSON Lines，包含账号、工作空间、成员、知识库文档和向量、提示词版本、运行记录、审计日志、评测实验和界面里保存的设置（密钥是加密的）。

**定时备份**：设置 `BACKUP_DIR` 后每 `BACKUP_INTERVAL`（默认 24h）备份一次，只保留最新的 `BACKUP_KEEP`（默认 7）份。docker compose 默认备份到数据卷里的 `/app/data/backups`；生产环境请把这个目录挂到宿主机，并同步到另一台机器或对象存储。

**异地备份**：在 `.env` 里配置对象存储后，每次备份完成都会再传一份上去，服务器损坏时可以从对象存储取回备份恢复。支持 S3 兼容的对象存储：华为云 OBS、阿里云 OSS、腾讯云 COS、MinIO、AWS S3。

```bash
BACKUP_S3_ENDPOINT=https://obs.cn-north-4.myhuaweicloud.com
BACKUP_S3_REGION=cn-north-4
BACKUP_S3_BUCKET=my-backups
BACKUP_S3_ACCESS_KEY=...
BACKUP_S3_SECRET_KEY=...
BACKUP_S3_VIRTUAL_HOST=true   # OBS / OSS / COS 填 true，MinIO 不填
BACKUP_S3_KEEP=30             # 对象存储里保留的份数
```

- 建议单独建一个只能读写这个桶的访问密钥，并给桶开启版本控制或防删除策略。
- 上传失败不影响本地备份，「平台管理 → 运维」会显示失败原因，日志里也有「异地备份上传失败」。
- 恢复时先从对象存储下载备份文件，再按下面的步骤恢复。

**手动备份**：

```bash
dapeng-agent backup -out dapeng-$(date +%F).jsonl.gz     # 写到指定文件（权限 0600）
dapeng-agent backup -dir /var/backups/dapeng -keep 30     # 写到目录并清理旧的
```

平台管理员也可以在“平台管理 → 运维”里点“立即备份”。

**恢复**（会清空当前数据库里的全部业务数据，再写入备份内容）：

```bash
docker compose stop app agent-py
docker compose run --rm app restore -in /app/data/backups/dapeng-20261217-020000.jsonl.gz -yes
docker compose up -d
```

- 整个恢复在一个事务里，文件不完整、被改过或者写入出错都会整体回滚，数据库保持原样。
- 恢复到新机器时要用**备份时的 `SECRET_KEY`**，否则界面里保存的模型 API Key 和连接器令牌解不开（需要重新填写），其他数据不受影响。
- 本地文件模式（没有 `DATABASE_URL`）直接备份 `DATA_DIR` 目录即可。

备份里有密码哈希和加密后的密钥，请按敏感数据保管，不要和 `SECRET_KEY` 放在一起。

## 4. 监控

| 地址 | 用途 |
|---|---|
| `GET /healthz` | 存活检查，进程在就返回 200 |
| `GET /readyz` | 就绪检查，数据库连得上才返回 200，否则 503 |
| `GET /metrics` | Prometheus 指标，需要 `Authorization: Bearer <METRICS_TOKEN>` |

`METRICS_TOKEN` 没设置时用 `AUTH_TOKEN`，两个都没设置时不开放 `/metrics`。

主要指标：

| 指标 | 说明 |
|---|---|
| `dapeng_up`、`dapeng_db_up` | 服务和数据库状态 |
| `dapeng_http_requests_total{method,route,code}` | 请求数，route 是路由模板（如 `/api/kb/docs/{id}`） |
| `dapeng_http_request_duration_seconds{route}` | 请求耗时直方图（流式对话按整个回答计算） |
| `dapeng_runs_total{kind,status}` | 对话、工作流、评测的运行次数和结果 |
| `dapeng_run_duration_seconds{kind}` | 一次运行的耗时 |
| `dapeng_llm_tokens_total{kind}` | 大模型 token 消耗 |
| `dapeng_tool_calls_total{tool,result}` | 工具调用次数和失败次数 |
| `dapeng_rate_limited_total{bucket}` | 被限流的请求 |
| `dapeng_backup_last_ok`、`dapeng_backup_newest_timestamp_seconds` | 备份情况 |

Prometheus 配置：

```yaml
scrape_configs:
  - job_name: dapeng-agent
    metrics_path: /metrics
    authorization:
      credentials: <METRICS_TOKEN>
    static_configs:
      - targets: ["10.0.0.5:8080"]
```

建议的告警：

```yaml
groups:
  - name: dapeng-agent
    rules:
      - alert: DapengDown
        expr: up{job="dapeng-agent"} == 0 or dapeng_db_up == 0
        for: 2m
      - alert: DapengHighErrorRate
        expr: sum(rate(dapeng_http_requests_total{code=~"5.."}[5m])) / sum(rate(dapeng_http_requests_total[5m])) > 0.05
        for: 10m
      - alert: DapengAgentFailures
        expr: sum(rate(dapeng_runs_total{kind="chat",status="error"}[15m])) / sum(rate(dapeng_runs_total{kind="chat"}[15m])) > 0.2
        for: 15m
      - alert: DapengBackupStale
        expr: time() - dapeng_backup_newest_timestamp_seconds > 2 * 86400
```

除了这些系统指标，“观测”页按工作空间展示回答质量：成功率、引用率、用户评价、P95 延迟、各工具的调用和失败情况，以及每次运行的完整链路。

## 5. 限流

按账号（或 API Key 所属账号）用令牌桶限流，超过时返回 `429` 和 `Retry-After`：

| 变量 | 默认 | 范围 |
|---|---|---|
| `RATE_LIMIT_CHAT` | 30 | 每个账号每分钟调用大模型的请求：对话、写操作确认、框架智能体、工作流、评测、检索调试、工具试调用、模型连通性测试 |
| `RATE_LIMIT_API` | 600 | 每个账号每分钟的其他请求 |
| `RATE_LIMIT_LOGIN` | 20 | 每个 IP 每分钟的登录尝试（同一账号连续输错密码还会被临时锁定） |

设为 0 表示不限。系统令牌（`AUTH_TOKEN`）不限流；Python 服务代用户回调 Go 后端时带着 `PY_SERVICE_TOKEN`，也不重复计数。

## 6. 数据保留

| 变量 | 默认 | 说明 |
|---|---|---|
| `RETENTION_DAYS` | 0（一直保留） | 自动删除超过这么多天的对话运行记录和工作流运行记录 |
| `AUDIT_RETENTION_DAYS` | 0（一直保留） | 自动删除超过这么多天的审计日志 |

启动时清理一次，之后每 6 小时一次；也可以在“平台管理 → 运维”里点“立即清理”，或执行 `dapeng-agent prune`。知识库、提示词版本、评测实验、账号和设置不会被自动清理。

按公司的合规要求设置，常见做法是运行记录保留 90 天、审计日志保留 365 天以上。

## 7. 上线检查清单

- [ ] `ADMIN_PASSWORD` 已改成强密码，首次登录后在“账号设置”里再改一次
- [ ] `SECRET_KEY` 已生成并另外保管；`POSTGRES_PASSWORD` 不是默认值
- [ ] HTTPS 反向代理、`COOKIE_SECURE=true`、`TRUST_PROXY=true`、`PUBLIC_URL` 已配置
- [ ] `/metrics` 只对内网开放，Prometheus 告警已接入
- [ ] `BACKUP_DIR` 已挂到宿主机并同步到异地，做过一次恢复演练
- [ ] `RETENTION_DAYS` / `AUDIT_RETENTION_DAYS` 符合合规要求
- [ ] 模型配置在“平台管理 → 模型”里测试通过，评测集通过率达标（`dapeng-agent eval -min-pass 0.8`）
- [ ] 业务系统连接器只授予只读或最小权限，写操作都需要人工确认
