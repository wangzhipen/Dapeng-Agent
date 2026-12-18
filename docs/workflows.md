# 工作流

工作流把多个步骤串成一个业务流程，可以在界面里编辑和试运行，也可以手动、定时或通过 Webhook 触发。

## 定义

内置流程放在 `workflows/*.yaml`，启动时加载。界面里新建或修改的流程保存在数据库里（每个工作空间单独一份），每保存一次生成一个版本，最多保留 50 个版本，可以随时查看和恢复。改过的内置流程在列表里标为「已修改」，删除后恢复成内置版本；没改过的内置流程不能删除。

```yaml
id: order-sync            # 小写字母、数字、- 和 _，2 到 64 个字符
name: 订单同步
category: 销售
inputs:
  - name: since
    required: true
schedule: "@daily 09:00"  # 可选，定时运行
schedule_inputs: { since: "1d" }
steps:
  - id: fetch
    type: http
    url: https://erp.example.com/api/orders?since={{inputs.since}}
    headers: { Authorization: "Bearer {{inputs.token}}" }
  - id: each
    type: loop
    items: "{{steps.fetch.body.orders}}"
    do: { type: code, code: "return { id: item.id, total: item.qty * item.price }" }
  - id: big
    type: condition
    if: "{{steps.each.count}} > 0"
    then: notify
    else: done
  - id: notify
    type: approval
    message: 有 {{steps.each.count}} 张订单需要同步
  - id: done
    type: end
    output: "{{steps.each.items}}"
```

步骤里用 `{{inputs.x}}` 引用输入，`{{steps.<步骤 id>.<字段>}}` 引用前面步骤的输出，循环体里还能用 `{{item}}` 和 `{{index}}`。

## 节点

| 类型 | 作用 | 主要字段 |
|---|---|---|
| `tool` | 调用工具（业务系统、面板等）。写操作要审批，除非 `auto_approve` | `tool`、`args` |
| `retrieve` | 知识库检索 | `query`、`top_k` |
| `llm` | 调用大模型，`json: true` 时解析成 JSON | `prompt` |
| `agent` | 把问题交给某个智能体 | `agent`、`question` |
| `http` | 调用外部 HTTP 接口，JSON 自动解析；GET/HEAD 直接发送，写请求（POST/PUT/PATCH/DELETE）要审批，除非 `auto_approve` | `method`、`url`、`headers`、`body`、`timeout` |
| `code` | 运行一段 JavaScript，`return` 的值就是输出；能读 `inputs`、`steps`、`item`、`index`，`console.log` 会记下来；最长 2 秒，不能访问网络和文件 | `code` |
| `set` | 设置变量，可以引用前面的结果 | `vars` |
| `loop` | 对列表的每一项运行一个步骤（`do`），最多 200 项；输出 `items`、`count`、`failed` | `items`、`max_items`、`do` |
| `condition` | 按条件走 `then` 或 `else` | `if`、`then`、`else` |
| `notify` | 发消息到通知渠道（企业微信、钉钉、飞书群机器人或 Webhook，在「成员 → 消息通知」里配置）；正文支持 Markdown，过长会截断 | `channel`（渠道 ID）、`title`、`message` |
| `approval` | 停下来等人工审批 | `message` |
| `end` | 结束流程并给出输出 | `output` |

每个步骤都可以设 `next`（跳到哪一步）、`continue_on_error`（失败也继续）和 `position`（编辑器里的位置）。

安全限制：
- HTTP 节点只能访问 http/https，不能访问云主机元数据等链路本地地址，最多跟随 3 次跳转，响应最多读 1 MB；鉴权类请求头在运行记录里会被隐藏。
- 循环体不能再嵌套循环，也不能跳转；循环体里的写操作必须 `auto_approve`，否则保存时就会被拒绝。

## 调试

- **试运行**：编辑中的草稿不用保存就能跑一遍，运行记录标为「试运行」，会保存当时的草稿，之后编辑也不影响这条记录。试运行里的写操作同样要审批。
- **单步调试**：给出前面步骤的模拟输出，只运行一个步骤，不留运行记录。写操作（写工具、写请求、含写操作的循环）只返回将要发送的内容，不会真的执行；条件节点返回会走向哪一步。
- **校验**：保存前检查字段、跳转目标、代码语法和定时规则。

## 触发

- **手动**：在界面里填写输入后运行。
- **定时**：`schedule` 支持 `@every 30m`（间隔）、`@daily 09:00`（每天）、`@weekdays 18:00`（工作日）、`@hourly`，以及标准的 5 段 cron 表达式（如 `0 9 * * 1-5`、`*/15 8-18 * * *`），按服务的时区（`TZ`）计算。每个工作空间的定时流程都会运行，修改后不用重启就生效。
- **Webhook**：在流程设置里开启后会生成这个流程专用的令牌（只显示一次，服务端只保存哈希），调用：

```bash
curl -X POST "https://agent.example.com/api/hooks/order-sync?workspace=default" \
  -H "X-Hook-Token: whk_..." -H "Content-Type: application/json" \
  -d '{"since":"1d"}'
```

请求体就是流程输入，可以为空。也可以用 `Authorization: Bearer whk_...`。全局的 `HOOK_TOKEN` 仍然可用，能触发所有流程。关闭 Webhook 后令牌立即失效。

## 消息通知

空间管理员在「成员 → 消息通知」里添加渠道（企业微信、钉钉、飞书群机器人或通用 Webhook），选择推送哪些事件：

- **等待审批**：带审批说明和平台链接，审批人不用一直盯着页面；
- **运行失败**：带失败原因；
- **运行完成**：带流程结果，适合把定时日报直接推到群里。

可以只推送指定的流程。试运行和单步调试不推送。机器人地址和签名密钥用平台主密钥加密保存，页面上只显示末尾几位；「发测试消息」可以确认地址、加签和关键词设置是否正确，最近一次发送的结果显示在列表里。

通用 Webhook 收到的是 JSON：`title`、`text`、`link`、`event`（approval / failed / succeeded / test）、`workspace`、`workflow`、`runId`；设置了签名密钥时，请求头 `X-Dapeng-Signature: sha256=<hex>` 是对请求体的 HMAC-SHA256。

## 服务重启

运行状态在每一步完成后都会保存。升级或重启服务时，正在运行的流程会在服务启动后从中断的那一步接着执行，之前完成的步骤不会重复执行：

- 大模型、知识检索、代码、条件、变量等只读步骤直接重新执行；
- 写操作（会修改业务数据的工具、POST/PUT/PATCH/DELETE 请求）可能已经执行了一半，改为「等待审批」，请先到业务系统确认是否生效：没有生效再同意，已经生效就拒绝；
- 循环里有写操作时无法判断处理到第几项，标记为失败，请检查后重新运行；
- 流程在中断期间发布了新版本、流程已删除，或同一次运行已经续跑 3 次仍未完成时，也标记为失败并写明原因。

等待审批中的运行不受重启影响。

## 接口

| 方法 | 路径 | 权限 | 说明 |
|---|---|---|---|
| GET | `/api/workflows` | 只读 | 流程列表 |
| GET | `/api/workflows/{id}` | 只读 | 流程定义 |
| POST | `/api/workflows` | 成员 | 新建；`{"definition":{...}}` 或 `{"template":"模板 id","definition":{"id":"新 id"}}` |
| PUT | `/api/workflows/{id}` | 成员 | 保存新版本；`{"definition":{...},"baseVersion":N,"note":"说明"}`，基于旧版本保存返回 409 |
| DELETE | `/api/workflows/{id}` | 管理员 | 删除（改过的内置流程恢复成内置版本） |
| GET | `/api/workflows/{id}/versions` | 只读 | 版本列表 |
| GET | `/api/workflows/{id}/versions/{v}` | 只读 | 某个版本的定义 |
| POST | `/api/workflows/{id}/versions/{v}/restore` | 成员 | 恢复到某个版本（生成新版本） |
| GET | `/api/workflow-templates` | 只读 | 模板 |
| POST | `/api/workflows/validate` | 只读 | 校验定义 |
| POST | `/api/workflows/test-run` | 成员 | 试运行草稿；`{"definition":{...},"inputs":{...}}` |
| POST | `/api/workflows/debug-step` | 成员 | 单步调试；`{"definition":{...},"step":"id","inputs":{...},"context":{"步骤 id":输出}}` |
| GET | `/api/workflows/{id}/yaml` | 只读 | 导出 YAML |
| POST | `/api/workflows/parse-yaml` | 只读 | 把 YAML 解析成定义（不保存） |
| POST / DELETE | `/api/workflows/{id}/webhook` | 管理员 | 开启（返回令牌）/ 关闭 Webhook |
| POST | `/api/workflows/{id}/run` | 成员 | 运行 |
| GET | `/api/workflow-runs?workflow=&limit=` | 只读 | 运行记录，可按流程筛选，最多 300 条 |
| POST | `/api/hooks/{id}?workspace=` | Webhook 令牌 | 外部触发 |
