# SQL Agent 当前链路与优化说明

更新日期：2026-11-25。适用于本目录独立模块。已参考 Vanna 2.x 补充用户上下文、检索工具、正确案例记忆、流式事件和执行后结果分析。真实外部模型质量仍需业务用例验收。

## 独立登录与权限工作区

前端参考紫色侧栏聊天布局，提供会话列表、聊天、SQL 审阅、执行详情、结果表格/图表与 CSV 导出、授权数据目录，以及管理员账号和表权限管理。账号和登录会话由独立服务维护，前端静态资源全部内置。

使用 bcrypt 存储密码，HttpOnly/SameSite Cookie 保存会话标识，写请求校验同源与 CSRF。账号启用状态、密码变更、Agent 使用权、角色及表/字段授权由后端检查，支持即时撤权。登录与管理工作区可在模型未配置时启动；就绪检查命令仍要求完整配置。

## 六项组件

| 组件 | 当前实现 | 边界 |
|---|---|---|
| ReAct | 模型选择受控工具，观察 SQL/成本错误后修正，再请求审批或澄清 | 发生在规划阶段；不能自行执行业务 SQL |
| Memory | 隔离的持久化会话和显式确认的长期 SQL 案例；自动检索及工具检索业务知识 | 会话最近 24 条消息/16000 字节/24 小时；正确案例每范围最多 200 条；不存结果行或长期偏好 |
| Function Calling | 原生 `tools`、`tool_choice`、`tool_calls` 和 `tool_call_id` 消息交互 | 单次一个工具，参数严格校验；不支持该协议的模型会失败 |
| Agent Loop | 步数、工具次数、时间、上下文、Token 预留预算和重复动作检测 | 超限后终止；不自动重放不确定的执行 |
| State Management | 审批与会话持久化、会话并发锁、执行权领取、重启恢复、提交中断阻断 | 每个状态目录一个服务实例；中断的规划需重新发起 |
| 安全 | 身份/角色、表字段授权、AST 防护、审批绑定数据源、EXPLAIN 成本检查、请求限额、结果外发开关 | 无行级租户隔离、统一结果脱敏或分布式配额；需要时由受控视图和外部策略补足 |

## 实际链路

```text
令牌认证 → 身份配额/并发 → 领取会话 → 载入授权目录与最近对话
 → 按权限检索业务知识与本人确认的 SQL 案例
 → 模型选择工具 → 服务端校验参数和权限 → 工具观察结果
        ↑                         ↓
        └──────── 预算内修正 ──────┘
 → 追问用户，或保存 SQL 等待审批
 → 用户明确批准 → 原子领取执行权 → 数据源/目录/配置复核
 → 再次 AST/成本检查 → MCP 只读查询 → 返回结果
 → 本地结果画像与图表 → 可选结果分析工具循环（默认关闭）
 → 用户确认结果正确 → 持久化案例 → 下一次检索
```

规划阶段保留五个受控工具：

1. `select_schema`：只允许选择当前角色已授权的表和字段。
2. `check_sql`：AST 校验并规范化 SQL，返回错误供模型修正。
3. `explain_sql`：检查上一条成功校验的 SQL；不执行业务查询。
4. `request_approval`：仅提交已校验、已通过成本检查的 SQL，无法代替用户批准。
5. `ask_user`：返回明确的澄清问题并结束本次循环。

另注册四个检索工具：`search_schema` 搜索授权表，`describe_schema` 读取最多 8 张授权表的字段，`search_knowledge` 检索当前角色和关联表均授权的业务知识，`search_examples` 搜索当前身份和数据策略范围内的正确案例。大目录可以按需发现；字段权限与 AST 检查使用完整授权目录。检索使用本地词项和中文双字匹配，相关性分数不代表 SQL 正确率。

用户批准并成功执行后，结果阶段可调用 `inspect_result`、`create_chart`、`finish_answer`。该阶段先检查结果样本，再生成解读；图表必须引用实际结果列且 Y 轴为数值。失败会保留结果并回退到本地画像，执行状态保持 `executed`。案例保存需要用户在执行后明确反馈，模型无法自行将未审核案例标为正确。

页面通过 SSE 展示阶段/工具状态，并提供表格、柱状/折线图、正确案例确认和撤回按钮。普通 JSON API 继续可用。进度、轨迹与案例不保存业务结果行。

模型没有直接执行 SQL 的工具。选表或 SQL 改变后必须重新校验和 EXPLAIN。实际执行失败后，可以补充需求重新规划，但必须产生新审批，不会自动重试未知结果的查询。

## 已修复的边界

- 审批指纹绑定数据源标识、数据库主机/端口/库名/执行账号、TLS、MCP 入口与版本、成本和策略版本。切换目标数据库会使旧审批失效，密码不进入指纹或轨迹。
- SQL JOIN 必须存在正向等值条件连接左右输入的限定字段，阻止恒真连接、同侧自等和用 OR 绕开连接约束；最多四个 JOIN。
- EXPLAIN 估算在规划与执行前都检查；规范化 SELECT 的执行包装加入服务端生成的 `MAX_EXECUTION_TIME` 提示。
- 会话和审批以 `committing` 中间态提交，未完成会话提交的任务不可执行。重启后转为 `planning_interrupted`。
- 执行前持久化 `executing`，同一审批仅领取一次；重启后不确定执行转为 `executing_interrupted`。
- 保存每次工具动作的名称与状态，不保存模型的隐藏思维过程或结果行；Node/npm 辅助进程不继承模型和 HTTP 令牌密钥。

## 默认预算和隐私

| 配置 | 默认值 |
|---|---:|
| `SQL_AGENT_MAX_STEPS` / `SQL_AGENT_MAX_TOOL_CALLS` | 10 / 10 |
| `SQL_AGENT_LOOP_TIMEOUT_SECONDS` | 60 |
| `SQL_AGENT_TOKEN_BUDGET` / `SQL_AGENT_MAX_OUTPUT_TOKENS` | 64000 / 2048 |
| `SQL_AGENT_CONTEXT_BYTES` | 96000 |
| `SQL_AGENT_MAX_ESTIMATED_ROWS` / `SQL_AGENT_MAX_QUERY_COST` | 100000 / 10000 |
| `SQL_AGENT_REQUESTS_PER_MINUTE` | 每身份 20 次 POST |
| `SQL_AGENT_USER_CONCURRENCY` / `SQL_AGENT_GLOBAL_CONCURRENCY` | 2 / 8 |
| `SQL_AGENT_SUMMARIZE_RESULTS` | false |

Token 预算在调用前使用序列化请求 UTF-8 字节数加输出上限作保守预留；服务返回有效 `total_tokens` 时按实际用量记账，缺失时才使用预留值。上下文体积仍单独受限。该值是本地预算，不是账单金额。历史很长时仍可能触发预算，需要新建会话或缩小范围。网页默认“找库找表”读取本地授权目录，不进入模型预算循环，完整入口见 [ARCHITECTURE.md](./ARCHITECTURE.md)。

结果模型分析默认关闭。显式开启后，`inspect_result` 最多发送 20 行且不超过 8000 字节的样本，模型分析最多 6 轮，并共享规划剩余的工具次数和 Token 预算。模型分析的忠实度仍须独立评测。问题、SQL、检索知识与案例仍会按规划需要发送给配置模型。

## DeepSeek 配置与验收

默认已切换为：

```dotenv
MODEL_BASE_URL=https://api.deepseek.com/v1
MODEL_NAME=deepseek-chat
MODEL_API_KEY=
```

当前未找到已配置的 DeepSeek Key，因此真实 `.env` 中该项留空待本地填写，未把 Qwen Key 发送到 DeepSeek。切换前的模型设置保存在忽略目录中的 `data/model-before-deepseek.env`。

填写后运行：

```powershell
go run ./cmd/server -check-model
go run ./cmd/server -check
go run ./cmd/eval -execute -dataset testdata/sqlagent/orders_cases.json -out sql-eval-deepseek.json
go run ./cmd/server
```

`-check-model` 不发送 Schema 或业务数据，只验证原生工具调用协议。更换模型和升级版本后，旧审批失效，需要重新生成。

## 验证方式和未验证范围

自动化用例覆盖工具协议、SQL 修正、越权拒绝、预算、审批防重、Schema 按需发现、知识授权、案例隔离/重启/撤回、结果分析错误修复及降级、SSE 进度和错误。HTTP 链路测试用固定模型与数据库响应验证检索→审批→结果分析→反馈→再次检索。另以本地固定模型连接真实 MySQL，验证 SQL 修正、EXPLAIN、MCP 执行与案例反馈召回。前端流解析验证 UTF-8 任意分块、错误和连接中断。

```powershell
go test -count=1 -cover -p 1 -timeout 90s ./...
go vet ./...
$env:SQL_AGENT_INTEGRATION='1'
go test -count=1 -p 1 -v -run TestIntegration -timeout 90s ./internal/runtime
Remove-Item Env:SQL_AGENT_INTEGRATION
```

固定模型响应测试不能证明 DeepSeek 的真实规划质量。当前仍需填写 DeepSeek Key 并完成真实模型回归。EXPLAIN 是估算，优化器提示不替代数据库资源治理；JSON 文件锁不提供跨实例协作。没有验证 Docker 镜像构建/容器运行、生产负载或行级租户隔离。
