# LangSmith 监测与混合召回

已按顺序接入 LangSmith REST 链路监测，再接入 Qwen Embedding + Qdrant + 关键词混合召回。二者独立开关，默认关闭；缺少密钥时不自动借用 `MODEL_API_KEY`、`JUDGE_API_KEY` 或全局 DashScope 密钥。原来的只读查询、权限、内部 Qwen 评测和全库自动定位保持生效。

## 1. 本地配置

项目 `.env` 已追加以下独立配置，已有值不会被覆盖。API Key 只在本地填写，不要提交到仓库或聊天。

```dotenv
LANGSMITH_TRACING=false
LANGSMITH_ENDPOINT=https://api.smith.langchain.com
LANGSMITH_API_KEY=
LANGSMITH_PROJECT=sql-agent
LANGSMITH_WORKSPACE_ID=

SQL_AGENT_HYBRID_RETRIEVAL=false
EMBEDDING_BASE_URL=https://dashscope.aliyuncs.com/compatible-mode/v1
EMBEDDING_MODEL=text-embedding-v4
EMBEDDING_API_KEY=
EMBEDDING_DIMENSIONS=1024
QDRANT_URL=http://127.0.0.1:6333
QDRANT_API_KEY=
QDRANT_COLLECTION=sql_agent_retrieval
HYBRID_TIMEOUT_SECONDS=8
HYBRID_TOP_K=12
HYBRID_RRF_K=60
HYBRID_MIN_SCORE=0.2
```

`LANGSMITH_WORKSPACE_ID` 仅在对应组织/工作区要求时填写。端点应与自己的 LangSmith 区域或部署匹配。Embedding 的 URL、模型和 Key 必须来自支持该模型的服务地域。`qwen-plus` 仍负责路由与评测，`text-embedding-v4` 单独负责向量化；项目不推断二者密钥是否通用。

先填 Key 并执行探针，成功后再把相应开关改为 `true`，重启应用。可以分别启用，不需要同时开启。

```powershell
# 只报告配置是否齐全，不输出任何密钥，也不调用模型。
go run ./cmd/integrations
# 真实 LangSmith 探针只发送一条测试元数据，不发送业务内容。
go run ./cmd/integrations -langsmith
# 检查/创建 Qdrant collection，不调用 Embedding。
go run ./cmd/integrations -qdrant
# 使用短测试文本调用真实 Embedding，并检查 Qdrant 的维度。
go run ./cmd/integrations -vector
# PowerShell 辅助命令，等价于对应 Go 探针。
./scripts/check-integrations.ps1 -LangSmith -Vector
```

## 2. Qdrant 运行与数据

本地使用 `qdrant/qdrant:v1.16.0`，持久化在项目 Compose 的命名卷 `sql-agent_sql-agent-qdrant`，端口仅绑定 `127.0.0.1:6333`。应用通过 REST API 创建 `sql_agent_retrieval` collection，默认 1024 维、Cosine 距离。

```powershell
docker compose --profile vector up -d qdrant
docker compose --profile vector ps qdrant
```

容器中的 SQL Agent 使用 `http://qdrant:6333`；宿主机程序使用 `.env` 中的 `http://127.0.0.1:6333`。启用混合召回后再部署完整应用时应一并启动 `vector` profile。

JSON 文件继续是目录、知识与确认案例的事实源，Qdrant 只是可重建索引。向量 payload 仅含 `namespace`、内容版本哈希、文档类型与文档 ID，不保存原始文本或业务行。Embedding 服务会接收当前授权的结构描述、业务知识或已经重新校验的案例文本；不会向它发送数据库密码、API Key 或查询结果行。

每次召回根据当前用户、角色、数据源、目录与知识策略、Embedding 模型版本划定命名空间。查询额外限定本次合法文档的内容哈希；即使旧向量仍物理保留，也不会被撤回或变更后的查询使用。当前没有自动清理旧命名空间的后台任务，运维应按保留周期维护索引；停用、删除连接不会自动销毁历史向量。

## 3. 混合召回链路

```mermaid
flowchart TD
    A[全库授权目录自动定位来源] --> B[来源内构建授权候选]
    B --> C[关键词检索]
    B --> D[独立 Embedding 模型]
    D --> E[Qdrant 向量检索]
    C --> F[RRF 融合、去重、限制数量]
    E --> F
    F --> G[Qwen 评测当前证据]
    G --> H[DeepSeek 规划、SQL 和成本校验]
    H --> I[受控只读查询及事实答案]
```

双路检索覆盖 Schema、业务知识和历史案例三个入口。首次索引按内容哈希幂等写入，后续只嵌入未索引或变更的文档。查询向量在进程内缓存 5 分钟，最多 256 项。一次最多 512 个候选文档、每条最多 16000 字节，Embedding 每批最多 16 条。

历史案例在发送给 Embedding 前，已经按当前身份复核选表、全部字段和 SQL AST；召回后仍只作为模式参考，当前查询照常重新规划和检查。Schema 发现工具仍可补充最初路由未选中的授权表。

融合公式为 `sum(1 / (k + rank))`，`k` 默认 60；关键词与向量分值不直接相加。相似度低于 `HYBRID_MIN_SCORE` 的向量候选被排除。这个阈值和 RRF 参数尚未完成业务样本校准，不能解释为正确概率。

Embedding 与 Qdrant 调用共享请求超时，新增用量计入规划预算。调用前按 UTF-8 字节保守预留，响应有有效用量时按实际记账。首次大量索引可能触发预算回退；这是有记录的回退，不会偷偷增加总预算。缓存、失败、超时、无效向量、维度不符均有测试。

向量不可用时回退关键词，不绕过后续 Qwen 评测。服务端 `retrieval` 事件保存 `lexical_ids`、`dense_ids`、融合后 ID、`fallback` 与 Token 用量；这些不会展示给普通用户。

## 4. LangSmith 观察范围

应用使用官方通用 `POST /runs/batch` 协议，不依赖 LangChain。一次 HTTP 请求有统一 trace ID，包含来源路由、模型调用、检索、评测、规划工具和只读执行子调用。后台审计文件的 `monitoring_trace_id` 可与 LangSmith 对应。

默认只上报模型名、阶段、耗时、Token 用量、数量、内部有效分数、错误码及问题/身份/SQL 哈希。不会上报完整 Prompt、原始 SQL、案例正文、结果行、连接凭据或原始模型错误。由于没有原始 Prompt，LangSmith 中不能直接重放全部业务上下文；详细业务审计仍在本地。金额费用不按未知价格编造，用量以 Token 和保守预算分别记录。

自动回答现使用证据与规则清单，分数仅作诊断。新增 `sql_agent.sql_rule_review` 阶段，监测决策、检查项数量、是否调用模型和脱敏失败码，不上报检查项正文或完整证据引用。实际 SQL 复核最多调用两次，结构修复也占用此预算；被截断的模型响应仍保留服务端报告的用量。执行权限不由 LangSmith 或诊断分数决定。

“结果正确，保存案例”和撤回操作会形成带真假值的反馈事件。它们目前是可追踪的调用事件，尚未映射到 LangSmith 独立的 feedback 评分 API。

上报在后台有界队列中执行：最多 64 批，每条链最多 512 个 run，每批最多 1 MiB；网络超时 3 秒，最多尝试 2 次。上报失败或队列满不会阻断查询，不把监测故障伪装为业务失败。进程关闭时限时刷新，强制终止可能丢失尚未上报的记录。实时外部服务成功状态以诊断探针和实际 LangSmith 项目为准，不以单元测试代替。

## 5. 同批用例对比

新增 `-retrieval-mode lexical|hybrid|config`。以下两次使用完全相同的目录、问题和历史案例。仅测召回，不调用规划/评测模型，不查询业务数据；hybrid 会调用真实 Embedding 并访问 Qdrant。

```powershell
go run ./cmd/eval -retrieval-only -retrieval-mode lexical -catalog testdata/sqlagent/orders_catalog.json -dataset testdata/sqlagent/orders_memory_cases.json -memory testdata/sqlagent/orders_memory.json -out data/evaluations/lexical-baseline.json
go run ./cmd/eval -retrieval-only -retrieval-mode hybrid -catalog testdata/sqlagent/orders_catalog.json -dataset testdata/sqlagent/orders_memory_cases.json -memory testdata/sqlagent/orders_memory.json -out data/evaluations/hybrid-candidate.json
# 一键运行两组并核对数据集、目录、案例哈希是否一致。
./scripts/compare-retrieval.ps1
```

报告保留数据集、目录、案例与检索版本标识，逐条输出命中、排名、耗时和回退。向量调用失败的测试会输出报告并以非零状态退出，不能拿其关键词回退结果声称 hybrid 已通过。

测真实 SQL 时使用原 `-execute` 数据集，并同样指定 `-retrieval-mode`。SQL 结果准确率、澄清、越权拦截和记忆命中继续分开统计，额外记录向量回退数和 Embedding 用量。当前 CLI 主要验证单来源引擎；全库自动路由另有 HTTP 与浏览器回归。3 条原有召回用例不是大规模语义质量证明。

## 本次验证与待配置项

已通过完整 Go 测试、静态检查、自动全库查询界面回归，以及真实本地 Qdrant 的索引/缓存/检索/身份与版本过滤测试。另有整链路测试将真实 Qdrant、本地 Embedding 与规划/评测模型模拟器、SQL 防护及 LangSmith 协议接收器串联，验证统一 trace ID、Token 字段和不上传正文/SQL/凭据。

关键词基线保存在 `data/evaluations/lexical-baseline.json`。2026-11-27 用户填入两个独立密钥后，真实 LangSmith 探针、Embedding 1024 维响应、DeepSeek 与 Qwen 原生工具调用均通过；已将项目 `.env` 的 `LANGSMITH_TRACING`、`SQL_AGENT_HYBRID_RETRIEVAL` 改为 `true` 并重启服务。

真实混合召回报告位于 `data/evaluations/hybrid-candidate.json`，与关键词基线的数据集、目录、案例哈希一致。3 条用例的 Top-1、Hit@2 均为 100%，MRR 为 1，没有向量回退；该小样本未体现相对关键词的提升，也不代表总体 SQL 准确率。

启用后的真实订单查询完成了自动全库定位、向量召回、Qwen 评测及只读执行，页面无 SQL 或分数展示。通过 LangSmith 云端 API 确认收到对应 `sql_agent.request` 根 trace 和 27 个子调用，根调用无错误。安全验收记录位于 `data/integration-validation/enabled-live-check.json`，不含密钥、Prompt 或结果正文。

本地 Qdrant 仅绑定 `127.0.0.1:6333`，当前未开启服务端 API Key 鉴权，因此客户端 `QDRANT_API_KEY` 留空。远程部署应在 Qdrant 服务端启用鉴权，再配置客户端同一密钥；仅填写客户端密钥不会自动保护服务端。当前状态可用 `go run ./cmd/integrations -qdrant` 重新检查。
