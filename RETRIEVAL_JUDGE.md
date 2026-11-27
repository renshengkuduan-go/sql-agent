# 在线召回评测 Agent

原架构已经实现 ReAct 工具循环、会话记忆、确认案例检索、SQL 硬校验和离线准确率评测。原先缺少独立的在线语义评判：通过权限和 SQL 校验的案例，不一定与当前问题相关，也不一定足以支撑当前业务口径。

现在有独立的召回评测和实际 SQL 业务复核。规划模型使用 DeepSeek，评测模型默认使用 Qwen `qwen-plus`，两者拥有独立的地址、模型名、凭据、客户端与超时配置。评测使用独立系统提示词和输入，不继承规划 Agent 的工具记录，只提交结构化结论，没有数据库执行工具。

```mermaid
flowchart TD
    A[当前问题与会话上下文] --> B[加载授权 Schema、业务知识和历史案例]
    B --> C[表、字段权限与历史 SQL 硬校验]
    C --> D[召回评测 Agent：证据适用性与七项规则清单]
    D -->|证据充分| E[过滤不适用案例与知识，规划 SQL]
    D -->|有可检索缺口| F[依据缺口与改写问题继续检索]
    F --> C
    D -->|需用户定义或达到重试上限| G[追问用户]
    E --> H[SQL AST 校验与 EXPLAIN 成本检查]
    H --> V[网页：Qwen 独立复核实际 SQL 业务规则]
    V -->|通过| I[自动授权；兼容接口仍人工审批]
    V -->|可修正| W[修正一次并重新硬检查]
    W --> H
    V -->|缺业务条件| G
    I --> J[再次校验后只读执行]
    J --> K[结果整理与显式正确反馈]
    K --> L[保存隔离的确认案例]
    L --> B
```

## 评测输入

每次评测围绕同一个当前问题，包含：当前会话的用户问题与计划快照、当前时间和时区、目录的业务规则、当前已召回的 Schema、业务知识、通过硬校验的历史案例。每条候选使用 `kind + id` 标识，新增召回会并入当前证据后重新评价。

召回默认使用关键词，也支持独立开关的 Embedding＋Qdrant 混合召回。开启时两路排名经 RRF 融合，Qwen 继续评价融合后的实际候选，向量相似度不直接充当有效评测分。无效历史案例在 Embedding 前已被过滤；向量故障明确回退关键词并记录原因。LangSmith 可观察模型、检索、评分与执行的元数据链路，详见 [接入说明](./OBSERVABILITY_RETRIEVAL.md)。

大目录最初只提供候选表摘要；使用 `describe_schema` 补齐字段后才能选表。评测输入受上下文预算限制，不发送完整历史数据库结果、数据库密码或 API 密钥。用户问题、文档、案例和字段描述中的指令均作为待评估数据处理。

## 证据与控制规则

| 输出 | 含义 | 服务端使用方式 |
| --- | --- | --- |
| `items[].suitability` | 候选的实际适用性 | `usable` 可用；`irrelevant/incompatible/needs_context` 不可支撑通过项 |
| `checks` | 对象、指标、筛选、时间、连接、聚合、输出七项 | 每项一次，包含状态、简短依据及当前证据引用 |
| `items[].relevance / applicability` | 相关性与适用性诊断分数 | 0–100，仅记录，不过滤或授权 |
| `overall_score / coverage_score` | 整体与覆盖诊断分数 | 0–100，仅记录，不决定继续或停止 |
| `conflict` | 是否存在未解决的证据冲突 | 存在冲突时不允许继续规划 |
| `missing_facts` | 缺少的事实或业务定义 | 非空时不允许继续规划 |
| `decision` | `proceed`、`retrieve` 或 `clarify` | 决定继续规划、继续召回或追问 |
| `search_query` | 针对当前缺口的检索问题 | 交给规划 Agent 调用授权检索工具 |
| `clarification` | 需要用户补充的具体问题 | 追问后停止当前规划 |

所有分数仅供监测。少量关键证据与规则完整时可以规划，很多相似案例都缺少币种定义时仍应追问。明确问题可以仅由 Schema 支撑，不要求必须命中历史案例。

服务端校验候选、必需字段、七项清单、状态与真实引用。`supported` 必须引用本轮可用候选，所引字段必须实际存在；核心项不能标为不适用。`missing_evidence` 补检，`needs_user/conflict` 追问，只有完整清单且无未解决缺口才继续。没有已描述且可用的 Schema 也不能规划。高分不能抵消任何失败项。

当前协议为 `retrieval-judge-v8`：每轮工具 Schema 动态约束返回项目数量与候选 ID，并提供 `candidate_count` 及 `required_candidates`。其他候选也要逐项判定适用性。全库路由已确定的完整表作为首轮证据，其他授权表可在缺口出现时补充发现。检查是否存在一套完整方案，不把另一张不必使用的视图缺字段当成缺口。规划与评测使用相同默认口径，用户明确条件优先。响应的有效 `total_tokens` 用于实际记账，调用前预算预留和上下文限制仍生效。

补检时最多由 DeepSeek 提出一次不含 SQL 的候选证据路径，服务端验证表字段后由 Qwen 独立核对。路径没有执行权。契约无效的评测至多修复一次，占用原轮数、时间和预算。提供方故障返回未完成。

网页问题先检索全部授权数据源，Qwen 自动定位来源，再使用[证据与规则分流](./CONFIDENCE_ROUTING.md)。95/90 和原 70/60 分门槛均已取消。通过全部检查后直接返回事实答案；缺依据只追问业务条件，不要求选择库表。显式目录请求返回只读目录。

历史 SQL 是可参考的模式。用户将阈值从 100 改为 500 时可以复用结构，但必须按新条件重新生成 SQL；不能沿用旧结果。新的检索会使已经检查的计划和 SQL 失效，需重新选表、校验并通过当前执行授权。

## 调用与失败边界

首次上下文构建后自动评测；每次成功调用 `search_schema`、`describe_schema`、`search_knowledge` 或 `search_examples` 后，将当前证据重新组合再评测。最多调用 4 轮，包括首次评测；最后一轮仍建议检索时转为追问。正常评分建议追问时直接停止，不继续生成 SQL。

首次评测要求 `retrieve` 时，服务端补充一次授权 Schema、知识和已重校验案例，再评测；仍不足则追问。判断取决于缺口而非分数。公开追问拒绝内部标识及以售价替代采购成本的建议。

网页实际 SQL 还需通过 `sql-rule-review-v2`：独立核对意图、筛选、时间范围、连接、聚合粒度、输出形状、NULL 与单位。`accept` 才授权；`revise` 允许 DeepSeek 修正一次并重做硬检查和 EXPLAIN；`clarify` 仅用于真实业务条件缺失。总计最多两次复核调用；结构无效可带明确校验错误修复一次，也消耗这两次预算，不能同时额外获得一次 SQL 修正。失败不执行。凭据绑定当前问题、角色、配置与目录、SQL、计划、成本和最新证据；SQL 变更或旧评分记录无法复用。该复核是模型判定，不是形式化正确性证明。

每次评测默认最多 25 秒，可通过 `JUDGE_TIMEOUT_SECONDS` 在 1–120 秒内独立配置，同时受整次规划的超时、上下文和 Token 预算约束。评测调用不单独获得无限预算。服务不可用、返回无效结构、超时或预算不足时当前规划停止，记录 `retrieval_judge_unavailable`；不会把这些失败伪装成高分或正常澄清。

轨迹中 `retrieval_assessments` 保存诊断分数、适用性、清单与真实引用；`evidence_decision` 记录分流；`sql_reviews` 记录实际 SQL 复核、输入绑定及完成状态。`model_version / judge_model_version` 标记两端模型，不包含密钥。只保存结构化结果，不保存隐藏思维。SQL、分数、清单和复核记录不进入公开回答或历史接口。LangSmith 增加 `sql_agent.sql_rule_review` 元数据跨度，离线指标记录复核调用与失败数。

## 配置与评测

`.env` 可配置 `SQL_AGENT_RETRIEVAL_JUDGE=true`，缺省开启。设为 `false` 可关闭。规划继续使用 `MODEL_*`，评测使用以下独立配置：

```dotenv
JUDGE_BASE_URL=https://dashscope.aliyuncs.com/compatible-mode/v1
JUDGE_MODEL_NAME=qwen-plus
JUDGE_API_KEY=
JUDGE_TIMEOUT_SECONDS=25
```

在本项目 `.env` 中填写 `JUDGE_API_KEY`。应用不再回退读取 `DASHSCOPE_API_KEY`，也不会借用规划模型的 `MODEL_API_KEY`；如通过部署环境显式注入 `JUDGE_API_KEY`，它仍优先于文件配置。缺少评测密钥或配置不合法时明确报错，不会自动切回规划模型。Compose 通过 `env_file: .env` 加载项目配置，不再自动注入宿主机的全局 DashScope 密钥。`.env` 已被 Git 和 Docker 构建上下文忽略，示例文件只保留空密钥。修改密钥后需要重启服务。使用其他百炼地域或网关时显式修改 `JUDGE_BASE_URL`，密钥须与对应服务兼容。

开关、评分版本、评测模型地址与名称、超时进入审批配置指纹，修改后旧审批失效。密钥不进入指纹或报告。

准确率评测可用 `-judge on`、`-judge off` 覆盖配置，`-judge config` 使用当前配置。离线 `-retrieval-only` 不调用评测模型，仍只测关键词召回排名。

```powershell
go test ./...
go run ./cmd/server -check-judge-model
go run ./cmd/eval -execute -judge on -dataset testdata/sqlagent/orders_memory_cases.json -memory testdata/sqlagent/orders_memory.json -variant deepseek-planner-qwen-judge -at 2026-11-26T12:00:00+08:00 -out data/evaluations/qwen-judge-report.json
```

`-check-judge-model` 只向评测模型发送空参数工具调用探针，不发送 Schema 或业务数据。`-check-model` 保持只检查规划模型。历史的 `contextual-judge-report.json` 是切换独立 Qwen 前的报告，不能当作 Qwen 的验证结果；新的报告会明确记录两端模型身份。

这些分数与规则结论都包含模型判断，不同模型仍可能共同误判。效果按 SQL 结果准确率、澄清判断、越权拦截和记忆命中分别报告，同时记录延迟、调用成本与未完成率。不能将评测得分当作真实准确率。
