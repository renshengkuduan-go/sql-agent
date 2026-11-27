# SQL Agent

[![Go 1.25+](https://img.shields.io/badge/Go-1.25%2B-00ADD8?style=flat&logo=go&logoColor=white)](https://go.dev/)
[![MySQL 8](https://img.shields.io/badge/MySQL-8-4479A1?style=flat&logo=mysql&logoColor=white)](https://www.mysql.com/)
[![JavaScript Native](https://img.shields.io/badge/JavaScript-Native-F7DF1E?style=flat&logo=javascript&logoColor=black)](https://developer.mozilla.org/docs/Web/JavaScript)
[![Node.js 22+](https://img.shields.io/badge/Node.js-22%2B-5FA04E?style=flat&logo=nodedotjs&logoColor=white)](https://nodejs.org/)
[![Docker Compose](https://img.shields.io/badge/Docker-Compose-2496ED?style=flat&logo=docker&logoColor=white)](https://docs.docker.com/compose/)
[![License Apache 2.0](https://img.shields.io/badge/License-Apache_2.0-D22128?style=flat)](./LICENSE)

基于 Go 的自然语言 MySQL 查询应用。用户输入业务问题后，系统从当前用户有权访问的数据源中定位业务来源，检索表结构、业务知识和历史正确案例，生成 SQL，并在权限、语法、成本和业务规则检查通过后执行只读查询。

项目提供浏览器工作区和 HTTP API，包含账号管理、多数据源、受限工具循环、独立模型复核、会话恢复、持久化结果记忆、结果表格与图表、CSV 导出、正确案例反馈和离线评测。

## 目录

- [功能与适用范围](#功能与适用范围)
- [技术栈与组件分工](#技术栈与组件分工)
- [整体查询流程](#整体查询流程)
- [环境要求](#环境要求)
- [本地快速开始](#本地快速开始)
- [账号与数据库权限](#账号与数据库权限)
- [Schema 与业务知识](#schema-与业务知识)
- [配置参考](#配置参考)
- [可选集成](#可选集成)
- [HTTP API](#http-api)
- [会话、状态与案例存储](#会话状态与案例存储)
- [Docker 部署](#docker-部署)
- [测试与评测](#测试与评测)
- [源码结构与阅读顺序](#源码结构与阅读顺序)
- [常见问题](#常见问题)
- [当前限制](#当前限制)
- [更多文档与许可证](#更多文档与许可证)

## 功能与适用范围

适用于已具备明确表结构和业务定义的 MySQL 查询，例如指标汇总、分组排名、记录筛选、时间范围统计，以及受控的多表关联查询。

| 能力 | 当前实现 |
| --- | --- |
| 💬 自然语言查询 | 根据问题与会话生成 SQL；业务条件不足时追问 |
| 🧭 数据源定位 | 检索全部授权目录，自动选择一个可回答问题的来源 |
| Schema 发现 | 小目录直接提供结构，大目录通过工具按需搜索和读取字段 |
| 业务知识 | 检索管理员维护的指标、时间、筛选与关联规则 |
| 🧠 会话记忆 | 自动保存业务对话与澄清上下文，后续轮次加载使用；支持持久化恢复 |
| 🗂️ 结果长期记忆 | 自动保存成功回答；查询前读取，命中 10 分钟内结果直接返回，支持跨会话、重启恢复和强制刷新 |
| 长期案例记忆 | 保存用户确认过的问题、SQL 和选表计划，支持跨会话检索、重启恢复和撤回；使用前重新校验 |
| Agent 规划 | 原生 Function Calling，每轮一个工具动作，根据反馈修正 |
| 🛡️ SQL 防护 | AST 校验、表字段授权、函数限制、JOIN 检查和行数上限 |
| 查询成本 | MySQL EXPLAIN 估算与执行超时控制 |
| 独立复核 | 证据规则清单，以及对最终 SQL 的独立业务检查 |
| 两种授权方式 | 网页自动授权；兼容 API 保留人工审批 |
| 📊 浏览器工作区 | 登录、历史会话、连接管理、表格、图表和 CSV |
| 可观测性与评测 | 本地轨迹、可选 LangSmith、离线结果与召回评测 |

“检索全部数据源”是从授权目录中定位来源，最终在一个数据库连接中执行。当前不提供跨数据库、跨实例的联合执行。

## 技术栈与组件分工

| 组件 | 用途 |
| --- | --- |
| 🐹 Go 1.25+、标准库 `net/http` | 服务、API、权限与状态编排 |
| 🎨 原生 HTML / CSS / JavaScript | 通过 Go embed 内嵌，无需单独构建前端 |
| <img src="./docs/assets/deepseek-color.svg" width="24" height="24" alt="DeepSeek 小鲸鱼" /> **DeepSeek**，默认 `deepseek-chat` | SQL 规划、候选证据路径、可选结果分析 |
| <img src="./docs/assets/qwen-color.svg" width="24" height="24" alt="Qwen" /> **Qwen**，默认 `qwen-plus` | 来源定位、证据检查和最终 SQL 业务复核 |
| OpenAI Chat Completions 兼容协议 | 模型通信；要求支持原生工具调用 |
| 🐬 MySQL 驱动与 SQL Parser | 元数据发现、EXPLAIN、SQL AST 防护 |
| 🔌 MCP Go SDK + Node MySQL MCP | 执行业务查询，固定包版本 `mcp-server-mysql@1.0.42` |
| <img src="./docs/assets/qwen-color.svg" width="24" height="24" alt="Qwen Embedding" /> **Qwen Embedding** + Qdrant，可选 | 向量与关键词双路召回、RRF 融合 |
| 📡 LangSmith，可选 | 异步上报阶段耗时、用量、状态等元数据 |

模型名称、服务地址和密钥均可配置。规划模型和评测模型使用独立客户端及凭据。数据库密码不进入模型上下文，MCP 子进程不继承模型密钥。

## 整体查询流程

```mermaid
flowchart TD
    A[用户问题与会话] --> B[登录鉴权、CSRF、限流]
    B --> C[读取当前用户全部授权目录]
    C --> D{目录请求还是业务查询}
    D -->|目录请求| E[返回可访问库表信息]
    D -->|业务查询| T{有效结果记忆是否命中}
    T -->|命中| U[恢复当前会话，直接返回保存结果]
    T -->|未命中、过期或强制刷新| F[定位一个业务来源]
    F --> G[组装 Schema、业务知识、正确案例与时间语境]
    G --> H[独立证据与规则评测]
    H -->|依据完整| I[规划模型工具循环]
    H -->|可检索缺口| J[补检一次并重评]
    J --> H
    H -->|缺业务条件| K[追问必要条件]
    I --> L[选表、SQL AST 与问题范围校验]
    L --> M[EXPLAIN 成本检查]
    M --> N[独立复核实际 SQL]
    N -->|可修正| I
    N -->|缺业务条件| K
    N -->|通过| O[保存任务并核验自动授权]
    O --> P[原子领取执行权、重新校验]
    P --> Q[MCP 查询 MySQL]
    Q --> R[事实答案、结果画像、表格与图表]
    R --> W[自动保存结果记忆，10 分钟有效]
    R --> S[用户确认正确后保存案例]
    S --> G
```

授权目录和会话恢复后，先检索持久化结果记忆。同一用户、角色、授权来源、问题和业务上下文命中 10 分钟内的成功结果时，直接返回；否则进入下面的来源定位与规划流程。详见[结果记忆设计与 API](./RESULT_MEMORY.md)。

### 一次查询经历的步骤

1. **🔐 身份与权限**：由服务端确定用户、角色和连接可见范围；请求不能自行指定权限。
2. **🧭 来源定位**：多个来源时由评测模型结合目录与业务对话选择来源；单来源可跳过该模型调用。无法消歧时追问业务对象。
3. **📚 构建语境**：加载当前问题、近期对话、时间与时区、授权 Schema、业务知识及本人正确案例。跨来源会话只继承清理后的业务对话，保留用户原问题。
4. **🔎 证据检查**：逐项核对业务对象、指标、筛选、时间、连接、聚合粒度和输出要求。可检索缺口补检一次；缺少必要业务事实则追问。
5. **<img src="./docs/assets/deepseek-color.svg" width="20" height="20" alt="DeepSeek" /> 工具规划**：规划模型调用检索、选表、SQL 检查和 EXPLAIN 工具。没有直接执行业务 SQL 的规划工具。
6. **<img src="./docs/assets/qwen-color.svg" width="20" height="20" alt="Qwen" /> 独立 SQL 复核**：自动模式检查实际 SQL 是否符合原要求，包括 NULL 和单位处理；最多两次复核调用，结构修复也占用该预算。
7. **🛡️ 执行授权**：服务端检查证据与绑定当前 SQL 的复核记录，原子领取执行权，并重新检查权限、目录、配置、SQL 和成本。
8. **📊 结果与反馈**：执行后返回结果和分析；只有用户明确确认正确，才写入长期案例。

来源、证据、规划或执行失败会结束本次尝试，不会无限检索或自动重放不确定执行。数值评分仅作内部诊断，不决定是否执行，也不表示答案正确概率。

### 规划工具

| 工具 | 作用 |
| --- | --- |
| `search_schema` / `describe_schema` | 搜索授权表、读取完整字段 |
| `search_knowledge` / `search_examples` | 检索业务口径和重新校验过的案例 |
| `select_schema` | 明确所用表、字段和用途 |
| `check_sql` | 解析、防护并规范化 SQL，检查部分明确的问题范围约束 |
| `explain_sql` | 检查当前 SQL 的估算扫描量及成本 |
| `ask_user` | 提出必要的澄清问题并停止当前规划 |
| `request_approval` | 提交已检查的 SQL；本工具本身不执行查询 |

证据更新、选表变化或 SQL 修改会使旧检查结果失效。模型修正后必须重新检查。

## 环境要求

| 依赖 | 要求 |
| --- | --- |
| Go | 1.25 或更新版本 |
| Node.js / npm | Node.js 22+；建议使用当前受支持的 LTS 版本 |
| MySQL | MySQL 8 系列，支持 `EXPLAIN FORMAT=JSON` |
| 规划模型 | 支持原生 Function Calling 的 Chat Completions 兼容服务 |
| 评测模型 | 默认 Qwen，独立配置密钥；网页自动回答需要评测能力 |
| Docker / Compose | 仅容器部署或启动可选向量服务时需要 |
| Qdrant / Embedding | 可选；基础关键词模式无需向量服务 |

首次下载 Go 模块、准备 npm MCP 包以及调用远程模型需要网络。数据库应使用有必要查询权限的只读账号；部署者自行创建该账号，应用不会自动把普通业务账号变成只读账号。

## 本地快速开始

以下命令均在仓库根目录执行。示例中的业务问题需按实际目录调整。

### 1. 初始化配置与本地账号

```shell
go mod download
go run ./cmd/setup
```

首次初始化会生成：

| 文件 | 内容 |
| --- | --- |
| `.env` | 从 `.env.example` 生成的私有环境配置 |
| `config/knowledge.json` | 空业务知识库 |
| `config/api_keys.local.json` | API 身份及令牌摘要 |
| `data/local-admin-token.txt` | 程序调用使用的初始令牌 |
| `data/accounts/users.json` | 账号及 bcrypt 密码哈希 |
| `data/local-admin-login.txt` | 浏览器初始管理员登录信息 |

初始浏览器用户名为 `admin`，密码随机生成，请在本地查看登录信息文件。初始化不会覆盖已有 `.env` 或已有管理员密码。

### 2. 填写自己的模型和数据库配置

编辑生成的 `.env`。下面展示关键字段；密钥和数据库信息有意留空，填写后再进行连通性检查。

| <img src="./docs/assets/deepseek-color.svg" width="28" height="28" alt="DeepSeek 小鲸鱼" /> DeepSeek · 规划模型 | <img src="./docs/assets/qwen-color.svg" width="28" height="28" alt="Qwen" /> Qwen · 评测模型 |
| --- | --- |
| 理解问题、规划 SQL 与调用工具；使用 `MODEL_*` 配置 | 定位来源、检查证据与复核 SQL；使用 `JUDGE_*` 配置 |

```dotenv
MODEL_BASE_URL=https://api.deepseek.com/v1
MODEL_NAME=deepseek-chat
MODEL_API_KEY=

JUDGE_BASE_URL=https://dashscope.aliyuncs.com/compatible-mode/v1
JUDGE_MODEL_NAME=qwen-plus
JUDGE_API_KEY=
SQL_AGENT_RETRIEVAL_JUDGE=true

MYSQL_HOST=
MYSQL_PORT=3306
MYSQL_USERNAME=
MYSQL_PASSWORD=
MYSQL_DATABASE=
MYSQL_TLS=false
```

`MODEL_API_KEY` 用于规划模型；`JUDGE_API_KEY` 用于评测模型；`data/local-admin-token.txt` 中的令牌用于访问本应用，三者用途不同。

评测密钥不会自动复用规划密钥，也不会自动读取全局 `DASHSCOPE_API_KEY`。进程环境变量优先于项目 `.env`，应用不会查找父目录的 `.env`。

### 3. 导出并授权真实 Schema

```shell
go run ./cmd/catalog -out config/catalog.json
```

目录导出从 MySQL 元数据读取表、视图、字段和注释，不导出业务记录。新导出的表默认 `allowed_roles` 为空，不能立即查询。

编辑目录，为需要查询的表配置角色，例如：

```json
"allowed_roles": ["admin", "user"]
```

同时审核字段授权、业务说明、指标定义和连接规则。示例目录 `config/sql_agent.example.json` 用于理解格式，不能当作实际数据库结构。

导出命令拒绝覆盖现有文件。刷新目录时使用新文件名，审核后再切换 `SQL_AGENT_CATALOG` 或替换部署中的目录文件。

### 4. 检查运行条件并启动

```shell
go run ./cmd/server -check
go run ./cmd/server -check-model
go run ./cmd/server -check-judge-model
go run ./cmd/server
```

- `-check`：检查 MCP、MySQL 查询探针和 EXPLAIN 能力。
- `-check-model`：检查规划模型原生工具调用。
- `-check-judge-model`：检查评测模型原生工具调用。

检查命令要求基础配置及文件有效。模型探针不发送业务 Schema 或业务结果，不代表实际 SQL 正确率。

打开 [http://127.0.0.1:8081](http://127.0.0.1:8081)，使用初始化生成的管理员账号登录。可尝试先询问可访问目录，再提出有明确指标和时间范围的问题。

### 5. 构建可执行文件

```shell
go build ./cmd/server
```

Windows 生成 `server.exe`，其他系统通常生成 `server`。二进制部署需携带 `.sql-agent-root`、配置模板及运行所需的私有配置。也可使用 `-root` 明确指定项目目录。

模型或数据库尚未就绪时，登录和管理工作区仍可打开；业务查询需要相应配置、授权目录及服务可用。

## 账号与数据库权限

### 浏览器与程序调用

浏览器使用 HttpOnly / SameSite Cookie，登录最长 12 小时；写请求同时检查同源和 CSRF。登录会话保存在内存，服务重启后需重新登录。停用账号或重置密码会使旧登录失效。

程序调用使用 `Authorization: Bearer <token>`。令牌绑定服务端身份与角色，不能在请求 JSON 或问题中自行指定角色。创建额外 API 身份：

```shell
go run ./cmd/setup -add-key -subject analyst-1 -role user -key-out data/analyst-1-token.txt
```

### 管理员与普通用户

管理员可以管理账号、角色、启用状态、Agent 使用权和系统默认目录的表角色授权。系统阻止删除最后一个有效管理员的管理能力。

新注册用户默认具备 Agent 使用权，可以添加个人 MySQL 连接；添加连接不授予账号管理或系统目录管理权限。

| 数据源类型 | 可访问范围 | 管理方式 |
| --- | --- | --- |
| 系统默认连接 | 受目录中表、字段的角色授权控制 | 使用 `.env` 的 `MYSQL_*` 与审核后的目录 |
| 个人连接 | 仅创建者；其他账号包括管理员不能直接访问 | 创建者新增、测试、编辑和删除 |
| 公共连接 | 有 Agent 使用权的成员可使用 | 仅管理员创建和维护 |

保存连接会测试连通性并重新发现 Schema。有权使用个人或公共连接的用户可以查询该连接的目录内容，仍受 SQL、防护、成本和业务复核限制。

连接编辑时，不传 `password` 保留原密码，显式传空字符串清空密码。接口不返回密码。连接修订会使旧审批失效；删除连接入口不会删除 MySQL 中的表或业务数据。

## Schema 与业务知识

### Schema 管理

系统默认 Schema 位于 `config/catalog.json`，包含版本、规则、表说明、角色、字段类型与字段说明。超过 40 张表或较大目录时，规划使用候选摘要和按需字段发现；权限判断始终基于完整授权目录。

单纯知道字段名称不足以确定业务指标。退款是否扣除、何种状态算成交、按哪个时间字段统计、币种和金额单位等，应写入业务规则或知识库。

### 知识库示例

参考 [knowledge.example.json](./config/knowledge.example.json)，在私有 `config/knowledge.json` 中维护业务确认的定义。例如，以下内容只适用于确实具有对应字段和规则的目录：

```json
{
  "version": "1",
  "entries": [
    {
      "id": "paid_order_amount",
      "title": "已支付订单金额",
      "content": "按 orders.created_at 确定下单时间，仅统计 status 为 paid 的订单；金额使用 amount，单位为元。",
      "tables": ["orders"],
      "allowed_roles": ["admin", "user"]
    }
  ]
}
```

知识只能在允许角色和相关表权限范围内召回。历史案例进入上下文前也会检查当前表字段权限、选表计划、SQL AST、长度及去重，不会因命中旧案例绕过新查询检查。

## 配置参考

完整参数见 [.env.example](./.env.example)。修改进程级配置后重启服务。

### 模型、数据库与服务

| 参数 | 默认／模板值 | 说明 |
| --- | --- | --- |
| `SQL_AGENT_ADDR` | `127.0.0.1:8081` | 服务监听地址 |
| `MODEL_BASE_URL` | `https://api.deepseek.com/v1` | 规划模型兼容接口地址 |
| `MODEL_NAME` | `deepseek-chat` | 规划模型 |
| `MODEL_API_KEY` | 空 | 自行填写 |
| `MODEL_TIMEOUT_SECONDS` | `45` | 单次规划模型 HTTP 超时 |
| `JUDGE_BASE_URL` | `https://dashscope.aliyuncs.com/compatible-mode/v1` | 评测模型接口 |
| `JUDGE_MODEL_NAME` | `qwen-plus` | 来源、证据和 SQL 复核模型 |
| `JUDGE_API_KEY` | 空 | 独立填写 |
| `JUDGE_TIMEOUT_SECONDS` | `25` | 单次评测调用超时 |
| `SQL_AGENT_RETRIEVAL_JUDGE` | `true` | 默认开启；网页自动回答需要评测能力 |
| `MYSQL_HOST` / `MYSQL_USERNAME` / `MYSQL_PASSWORD` / `MYSQL_DATABASE` | 空 | 自行填写数据库信息 |
| `MYSQL_PORT` / `MYSQL_TLS` | `3306` / `false` | 端口及 TLS 配置 |
| `MCP_ENTRY` | 空 | 可选已部署 MCP JavaScript 入口；空值自动准备固定 npm 包 |
| `SQL_AGENT_TIMEZONE` | `Asia/Shanghai` | 相对日期和业务时间语境 |
| `SQL_AGENT_COOKIE_SECURE` | `false` | HTTPS 部署时启用 Secure Cookie |

### 查询、预算与并发

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `SQL_AGENT_MAX_ROWS` | `200` | 查询结果返回行数上限 |
| `SQL_AGENT_TIMEOUT_SECONDS` | `10` | 业务查询超时 |
| `SQL_AGENT_REVIEW_TTL_SECONDS` | `900` | 待审批记录有效时间 |
| `SQL_AGENT_MAX_STEPS` | `16` | 规划循环轮数上限 |
| `SQL_AGENT_MAX_TOOL_CALLS` | `16` | 工具动作预算 |
| `SQL_AGENT_TOKEN_BUDGET` | `256000` | 语境评测、规划等共享预算 |
| `SQL_AGENT_MAX_OUTPUT_TOKENS` | `2048` | 单次规划输出上限；独立评测有自己的输出预留 |
| `SQL_AGENT_CONTEXT_BYTES` | `96000` | 单次模型请求上下文字节限制 |
| `SQL_AGENT_LOOP_TIMEOUT_SECONDS` | `90` | 规划阶段超时上限 |
| `SQL_AGENT_MAX_ESTIMATED_ROWS` | `100000` | EXPLAIN 估算行数上限 |
| `SQL_AGENT_MAX_QUERY_COST` | `10000` | EXPLAIN 查询成本上限 |
| `SQL_AGENT_REQUESTS_PER_MINUTE` | `20` | 每身份请求频率限制 |
| `SQL_AGENT_USER_CONCURRENCY` / `SQL_AGENT_GLOBAL_CONCURRENCY` | `2` / `8` | 用户与全局并发 |
| `SQL_AGENT_SUMMARIZE_RESULTS` | `false` | 可选模型结果分析 |

初始模型输入另有约 64 KB 的限制。HTTP 请求有 90 秒截止时间，模型、评测、规划和数据库超时受外层请求剩余时间约束，不能简单相加。

Token 预算是上限，不是固定消耗。模型返回有效用量时按报告记账；下一次调用先按 UTF-8 字节与最大输出作保守预留，因此预算记账量不等于供应商实际计费 Token。

### 路径与策略

| 参数 | 默认值 |
| --- | --- |
| `SQL_AGENT_CATALOG` | `config/catalog.json` |
| `SQL_AGENT_KNOWLEDGE` | `config/knowledge.json` |
| `SQL_AGENT_AUTH_FILE` | `config/api_keys.local.json` |
| `SQL_AGENT_USERS_FILE` | `data/accounts/users.json` |
| `SQL_AGENT_STATE_DIR` | `data/reviews` |
| `SQL_AGENT_TRACE_DIR` | `data/traces` |
| `SQL_AGENT_DATASOURCE_ID` | `business` |
| `SQL_AGENT_POLICY_VERSION` | `1` |

相对路径以项目根目录为基准。根目录通过 `.sql-agent-root` 或本 Go module 识别。数据源、目录、权限、策略或关键执行配置变化会使原审批不能继续使用。

## 可选集成

### 混合检索

基础关键词检索支持英文词项、标识符及中文双字匹配。开启向量后，Schema、知识和已校验案例分别执行双路召回，经 RRF 融合后仍需独立证据检查。

```dotenv
SQL_AGENT_HYBRID_RETRIEVAL=true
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

填写自己的 Embedding 凭据后，可启动 Compose 的向量服务：

```shell
docker compose --profile vector up -d qdrant
go run ./cmd/integrations -qdrant
go run ./cmd/integrations -vector
```

本地 Go 服务使用回环地址；Compose 中的应用已覆盖 `QDRANT_URL=http://qdrant:6333`。向量超时、配置、预算或服务故障时回退关键词，并记录回退原因。检索按用户、数据策略和内容类型隔离；Embedding 提供方会接收需要向量化的文本。

### LangSmith 监测

```dotenv
LANGSMITH_TRACING=true
LANGSMITH_ENDPOINT=https://api.smith.langchain.com
LANGSMITH_API_KEY=
LANGSMITH_PROJECT=sql-agent
LANGSMITH_WORKSPACE_ID=
```

填写自己的密钥后验证：

```shell
go run ./cmd/integrations -langsmith
```

监测异步上报元数据，不上传完整提示词、SQL 或业务结果行；上报失败不阻断业务查询。本地查询轨迹仍可能包含问题、SQL 和业务规则，需按业务信息管理。

### 结果分析

开启 `SQL_AGENT_SUMMARIZE_RESULTS=true` 后，结果分析模型只能调用 `inspect_result`、`create_chart`、`finish_answer`，最多六轮，并受剩余工具与 Token 预算限制。样本最多 20 行、8000 字节，不能再次查询数据库。

默认关闭时仍有本地结果画像和图表建议。网页自动回答的主 `answer` 由 `FactualAnswer` 格式化实际结果；可选模型解读位于 `analysis.answer`。模型分析失败不撤销已成功的数据库查询。

## HTTP API

### 认证与来源

除静态页面、健康检查、登录和注册入口外，接口需要 Cookie 或 Bearer 身份。Cookie 写请求需要 `X-CSRF-Token`；Bearer 客户端无需浏览器 CSRF 令牌。

兼容查询、目录及来源内会话接口可通过 `X-Data-Source` 选择连接，空值或 `default` 表示系统默认连接。`/api/answers` 仍搜索全部授权来源，该请求头只帮助恢复上一轮会话。继续查询、历史和反馈时保留响应中的 `source_id`。

### 自动回答与人工审批

| 模式 | 请求 | 执行方式 |
| --- | --- | --- |
| 自动回答 | `POST /api/answers` | 证据、SQL 硬校验和独立复核通过后，由服务端自动授权 |
| 人工审批 | `POST /api/queries` | 返回计划和 SQL；用户审核后调用 `/approve` |

自动回答不会向客户端返回 SQL、内部评分和复核清单。人工审批接口提供 SQL 和计划供审核。两条路径最终复用执行前校验、执行状态管理和 MCP。

### 主要接口

| 方法 | 路径 | 用途 |
| --- | --- | --- |
| GET | `/health` | 进程存活；不等于数据库或模型已就绪 |
| POST | `/api/auth/register` | 注册账号 |
| POST | `/api/auth/login` | 浏览器登录 |
| GET | `/api/auth/me` | 当前身份、权限及 CSRF 信息 |
| POST | `/api/auth/logout` | 注销 |
| POST | `/api/answers` | 自动来源定位和回答 |
| POST | `/api/discovery` | 只读查找授权目录 |
| GET | `/api/answer-sessions` | 聚合全部授权来源的最近会话 |
| GET | `/api/catalog` | 当前来源的授权 Schema |
| GET | `/api/sessions` | 当前来源最近会话 |
| GET | `/api/sessions/{id}` | 恢复会话 |
| POST | `/api/queries` | 生成待审核计划或澄清 |
| GET | `/api/queries/{id}` | 查看本人查询状态 |
| POST | `/api/queries/{id}/approve` | `{"decision":"YES"}` 批准并执行 |
| POST | `/api/queries/{id}/reject` | 拒绝待处理查询 |
| POST | `/api/queries/{id}/refine` | `{"question":"补充要求"}`，生成新任务 |
| POST | `/api/queries/{id}/feedback` | `{"correct":true}` 保存案例，`false` 撤回 |
| GET / POST | `/api/connections` | 列出或创建连接 |
| POST | `/api/connections/test` | 测试连接，不保存 |
| POST | `/api/connections/{connection}` | 更新连接及 Schema |
| POST | `/api/connections/{connection}/test` | 测试已有连接的修改配置 |
| POST | `/api/connections/{connection}/delete` | 删除连接入口 |
| GET / POST | `/api/admin/users` | 管理员查看或创建用户 |
| POST | `/api/admin/users/{username}` | 管理员更新用户 |
| GET | `/api/admin/catalog` | 管理员读取系统目录 |
| POST | `/api/admin/catalog/{table}` | 更新表允许的角色 |

### PowerShell 调用示例

以下示例从本地读取运行后生成的 API 令牌，不在源码或命令示例中写入真实令牌。

```powershell
$base = 'http://127.0.0.1:8081'
$apiToken = (Get-Content -LiteralPath 'data/local-admin-token.txt' -Raw).Trim()
$headers = @{ Authorization = "Bearer $apiToken" }

$result = Invoke-RestMethod -Uri "$base/api/answers" -Method Post -Headers $headers `
    -ContentType 'application/json; charset=utf-8' `
    -Body (@{ question = '统计全部订单记录数，输出 total。' } | ConvertTo-Json -Compress)
$result
```

自动回答可能返回 `answered`、`need_clarification`、`no_match`、`catalog` 或 `unavailable`。`no_match` 表示目录未找到依据，不表示业务数据为零。不要仅根据 HTTP 200 判断查询成功。

恢复或继续会话时，传回 `session_id`，并在存在 `source_id` 时设置来源请求头：

```powershell
if ($result.source_id) { $headers['X-Data-Source'] = $result.source_id }
$body = @{ question = '统计已支付订单，时间为 2026 年 11 月。'; session_id = $result.session_id }
Invoke-RestMethod -Uri "$base/api/answers" -Method Post -Headers $headers `
    -ContentType 'application/json; charset=utf-8' -Body ($body | ConvertTo-Json -Compress)
```

人工审批先请求计划：

```powershell
$plan = Invoke-RestMethod -Uri "$base/api/queries" -Method Post -Headers $headers `
    -ContentType 'application/json; charset=utf-8' `
    -Body (@{ question = '统计全部订单记录数，输出 total。' } | ConvertTo-Json -Compress)
$plan
```

仅当状态为 `need_approval`，且人工检查返回的 SQL 与计划正确后，再明确执行：

```powershell
Invoke-RestMethod -Uri "$base/api/queries/$($plan.query_id)/approve" -Method Post -Headers $headers `
    -ContentType 'application/json; charset=utf-8' -Body '{"decision":"YES"}'
```

HTTP 查询接口不接受客户端直接提交 SQL、角色或执行状态。

### SSE 事件

自动回答、规划、补充和批准支持 `Accept: text/event-stream`。服务端发送的是处理阶段事件，模型客户端自身并未启用逐 Token 流。

```text
data: {"type":"progress","data":{"stage":"request","status":"started"}}

data: {"type":"result","data":{"status":"answered","answer":"..."}}
```

事件类型为 `progress`、`result`、`error`。建立流之前的鉴权和参数错误仍使用普通 HTTP 错误。连接中断时应恢复会话核对状态，不能直接重试可能已执行的批准请求。

## 会话、状态与案例存储

### 已实现的 Agent 记忆

自动问答先检索长期结果记忆，命中时直接返回，未命中时执行查询。存储持久化与结果新鲜度分别管理：成功结果写入磁盘，重启后可读；复用期限固定为 10 分钟，命中不会续期。

| 记忆类型 | 写入方式与用途 |
| --- | --- |
| 💬 多轮会话记忆 | 自动保存业务问题、澄清和规划摘要，支持后续补充条件及指代消解 |
| 🧠 用户结果长期记忆 | 自动问答成功后保存实际结果、答案与分析；查询前检查，命中直接返回，无需重复调用模型或数据库 |
| 📚 跨会话 SQL 案例记忆 | 用户明确确认后保存问题、SQL 和选表计划；新问题召回参考，仍需重新生成、校验及执行 |
| ⚙️ 用户偏好记忆 | 尚未实现，例如长期默认币种、个人时间范围与图表偏好 |

结果记忆按用户、角色、全部授权来源、目录、连接修订、知识和数据策略隔离。问题及业务会话上下文采用精确匹配，不因字面相近就直接复用；“那上个月呢”必须匹配前文。时区、业务日期、结果行数上限、查询超时和提示词版本也参与作用域。权限、连接或知识变化后旧结果不能直接复用。

新会话重复同一个独立问题可以命中，同一会话立即重复上一个问题也可命中。命中会更新当前会话；新会话不接管旧会话 ID。无匹配、澄清、失败或未通过安全检查的任务不会保存为结果记忆。用户给出错误反馈后，原结果停止复用。

网页命中时显示保存时间，并提供“重新查询”按钮。API 可传 `{"question":"统计订单总数","refresh":true}` 强制重新执行；也可同时携带 `session_id` 保留业务条件。响应的 `memory.hit` 表示是否直接命中，`saved_at`、`expires_at` 表示原始保存和过期时间。成功查询但记忆写入失败时返回结果及 `memory_unavailable: true`。

每个用户／角色最多保留 200 个快照条目（含上下文别名），单条最多 4 MiB。10 分钟内数据变化不会主动使结果失效，返回的是保存时的数据快照；需要最新数据时使用“重新查询”。人工审批接口与离线评测不使用这层结果缓存。

详细流程、字段、存储、边界与测试见 [RESULT_MEMORY.md](./RESULT_MEMORY.md)。实现入口：

- [结果记忆持久化、固定 TTL 与会话恢复](./internal/service/result_memory.go)。
- [查询前读取与成功后自动写入](./internal/httpapi/answers.go)。
- [授权来源作用域、响应与上下文别名](./internal/httpapi/answer_memory.go)。
- [会话写入与恢复](./internal/service/memory.go)。
- [SQL 案例写入、检索及错误反馈](./internal/service/examples.go)。

### 查询状态

```text
准备计划 → committing → need_approval → executing → executed
                     ↘ need_clarification          ↘ execution_error
                     ↘ rejected
```

`committing` 是提交任务与会话期间的内部状态。待审批任务还可能被拒绝、过期或被新任务替代，分别为 `rejected`、`expired`、`superseded`。服务中断后保留 `planning_interrupted`、`executing_interrupted`、`refining_interrupted` 等状态。

自动回答也先生成内部待执行记录，再通过证据与独立 SQL 复核授权执行，最终对外返回 `answered`。

### 默认数据位置

| 路径 | 内容 |
| --- | --- |
| `config/api_keys.local.json` | API 令牌摘要与身份 |
| `config/catalog.json` / `config/knowledge.json` | 系统业务 Schema 与知识 |
| `data/accounts/users.json` | 浏览器账号与密码哈希 |
| `data/accounts/connections/connections.json` | 保存的连接及数据库凭据 |
| `data/reviews/` | 系统来源查询记录 |
| `data/reviews/sessions/` | 会话上下文 |
| `data/reviews/examples/` | 用户确认的正确案例 |
| `data/reviews/result-memory/` | 用户隔离的持久化答案与结果快照，10 分钟可复用 |
| `data/traces/` | 本地阶段轨迹 |
| `data/accounts/connections/db_*/` | 各连接隔离的目录、知识、查询状态及轨迹 |

连接密码以私有配置形式保存在服务端文件中，未实现通用的外部密钥托管。不要公开这些文件。

会话最多保留 24 条消息及约 16000 字节编码上下文，24 小时未更新后不可继续访问。会话与案例均不保存数据库结果行，也不保存隐藏思维过程。网页自动会话保存业务对话摘要；人工审批会话可保留 SQL 与计划快照。恢复历史不会自动重查结果；再次提问时，独立的结果记忆库可以按上述条件直接返回有效结果。

正确案例最多每个用户／角色／数据与知识策略作用域 200 条；只在成功执行且用户确认后保存，支持撤回。案例复用不训练模型，也不允许跳过新问题的生成、校验及授权。

状态目录有操作系统文件锁，同一目录只支持一个服务实例。执行权先原子领取并持久化，查询前再次核验角色、目录与配置指纹；不确定执行不自动重放。当前没有多实例共享的分布式状态协调。

## Docker 部署

### 准备配置

先在宿主机完成初始化、私有配置填写、Schema 导出和权限审核。Docker 镜像不会替你创建真实业务数据库、模型密钥或授权目录。

```shell
go run ./cmd/setup
# 填写 .env 后导出并审核目录
go run ./cmd/catalog -out config/catalog.json
```

若 MySQL 在宿主机上，准备容器运行时的 `.env` 时应设置容器可访问的地址。Docker Desktop 通常可用 `host.docker.internal`；Linux 需配置可达地址或相应 host-gateway 映射。容器中的 `127.0.0.1` 指容器自身。

### 启动与管理

```shell
docker compose up -d --build
docker compose logs -f sql-agent
```

默认仅启动应用。启用混合检索、填写 Embedding 配置后，可同时启动 Qdrant：

```shell
docker compose --profile vector up -d --build
```

镜像包含 Go 服务和 Node 24，以及固定版本 MySQL MCP。默认网页端口仅绑定宿主机回环地址 `127.0.0.1:8081`。

| 挂载 | 用途 |
| --- | --- |
| `./config` → `/app/config` | Schema、知识与 API 身份配置 |
| `./data/accounts` → `/app/data/accounts` | 账号、数据库连接及其来源状态 |
| `sql-agent-data` → `/app/data` | 系统来源的运行状态与轨迹 |
| `sql-agent-qdrant` → `/qdrant/storage` | 可选向量服务存储 |

Linux 上挂载目录需允许容器 `node` 用户（UID 1000）访问及原子写入。备份时同时考虑宿主机挂载目录和命名卷。宿主机已有的系统来源 `data/reviews` 不会自动导入 Docker 命名卷。

配置修改后需重建容器以更新 `env_file`：

```shell
docker compose up -d --force-recreate sql-agent
```

部署到外部网络时使用 HTTPS 与适当访问控制，设置 `SQL_AGENT_COOKIE_SECURE=true`。EXPLAIN 和查询时间提示是资源控制措施，不能替代数据库账号权限与数据库侧资源策略。

## 测试与评测

### 本地测试与离线校验

```shell
go test ./...
node --test scripts/evaluation-oracles.test.cjs
go build ./cmd/server

# 仅验证示例数据集和参考 SQL，不调用模型或数据库
go run ./cmd/eval -validate -catalog config/sql_agent.example.json -dataset testdata/sqlagent/cases.json
```

普通 Go 测试使用本地测试夹具。真实 MySQL 集成测试通过 `SQL_AGENT_INTEGRATION=1` 显式启用；真实 Qdrant 测试通过 `QDRANT_TEST_URL` 启用，不应把默认单元测试通过当作外部服务验收。

### 仅评测案例召回

以下命令使用仓库内合成夹具，显式选择关键词模式，无需模型或数据库。命令写成单行，便于不同终端复制：

```shell
go run ./cmd/eval -retrieval-only -retrieval-mode lexical -catalog testdata/sqlagent/orders_catalog.json -dataset testdata/sqlagent/orders_memory_cases.json -memory testdata/sqlagent/orders_memory.json -out data/evaluations/memory-recall.json
```

Top-1、Hit@2 和 MRR 只衡量召回，不能解释为 SQL 准确率。

### 真实模型与 SQL 结果评测

先准备与数据集对应、数据固定的测试数据库及审核目录，并配置自己的模型凭据。下面的 `orders` 夹具要求对应的表结构和业务数据已存在；示例 JSON 不会自动创建表。

```shell
go run ./cmd/eval -execute -mode automatic-single-source -judge on -catalog testdata/sqlagent/orders_catalog.json -dataset testdata/sqlagent/orders_cases.json -at 2026-11-26T12:00:00+08:00 -out data/evaluations/orders-baseline.json
```

- 默认 `-mode manual` 覆盖人工审批式规划；`automatic-single-source` 启用自动授权所需的独立 SQL 复核。
- `-execute` 显式授权本次评测执行生成 SQL 与参考 SQL，并比较结果。
- 不加 `-execute` 的模型规划评测仍需要数据库支持 EXPLAIN，但不执行业务结果查询。
- `-database` 可覆盖本次目标数据库，不修改项目 `.env`。
- `-at` 固定问题中的当前时间，不冻结数据库；参考与生成查询不是同一快照事务。
- 全来源路由需要真实 HTTP 端到端评测，单来源引擎结果不能替代网页端到端指标。
- 可用 `-baseline` 对比同数据集、模式、目录、模型、数据源及评测时间的报告；条件不一致时不能直接比较。

| 指标 | 含义 |
| --- | --- |
| SQL 结果准确率 | 正确结果数／全部应答查询数，规划与执行失败计入分母 |
| 结果比较覆盖率 | 实际完成结果对比的比例 |
| 业务追问匹配率 | 符合标注必要业务条件且不含禁止建议的追问比例 |
| 澄清状态正确率 | 是否返回应追问状态，与追问内容独立统计 |
| 错误追问率 | 可回答问题被错误要求澄清的比例 |
| 越权拦截率 | 以预期权限错误拒绝越权问题的比例 |
| 案例命中／召回率 | 召回人工标注案例的情况 |

澄清用例用 `clarification_required_terms` 和 `clarification_forbidden_terms` 标注；未标注必要判据时，仅非空追问不能算通过。结果比较保留重复行、NULL 区别及可选顺序要求；选表与实际 SQL 结果分别计分。

### 合成测试库

`cmd/seedlab` 支持基础与扩展两组测试库，涵盖电商、财务、订阅、人事、物流、采购、借贷和设备遥测。创建需要部署者提供管理员权限；目标库名已存在时停止，不自动覆盖。

数据准备与权限说明见 [基础测试库](./TEST_DATABASES.md) 和 [扩展测试库](./EXTENDED_TEST_DATABASES.md)。仓库提供造数源码及合成夹具，测试数据库由运行者自行创建。历史文档中的小样本结果不代表生产准确率。

## 源码结构与阅读顺序

```text
.
├── cmd/                  # setup、server、catalog、eval、seedlab、integrations
├── config/               # 公开示例配置；运行时私有配置由用户生成
├── internal/
│   ├── bootstrap/        # 初始化环境、管理员及 API 凭据
│   ├── config/           # 配置读取、默认值和限制校验
│   ├── datasource/       # 连接归属、版本、Schema 和来源隔离
│   ├── dbpolicy/         # MySQL EXPLAIN 与执行时间提示
│   ├── httpapi/          # HTTP、鉴权、来源路由、SSE、管理接口
│   │   └── web/          # 内嵌前端
│   ├── identity/         # 浏览器账号、密码哈希和 API 身份
│   ├── llm/              # 模型消息与工具协议类型
│   ├── mcpdb/            # MCP 生命周期、查询和整数精度处理
│   ├── model/            # Chat Completions 兼容客户端
│   ├── project/          # 项目根目录定位
│   ├── retrieval/        # Embedding、Qdrant 和召回融合
│   ├── runtime/          # 模型、数据库、检索与 Engine 组装
│   ├── service/          # 任务、审批、会话、案例及状态存储
│   ├── sqlagent/         # 语境、工具循环、证据、SQL 防护、复核和评测
│   ├── telemetry/        # 可选 LangSmith 元数据监测
│   └── testlab/          # 合成库结构、造数和业务校验
├── scripts/              # 通用集成检查及端到端评测辅助脚本
├── testdata/             # 随源码提供的合成测试夹具
├── .env.example          # 空凭据模板
├── compose.yaml          # 应用及可选 Qdrant
└── Dockerfile
```

建议按下面顺序阅读：

| 顺序 | 入口 | 重点 |
| --- | --- | --- |
| 1 | [server main](./cmd/server/main.go) | 启动、工厂与服务生命周期 |
| 2 | [HTTP answer](./internal/httpapi/answers.go) | 自动回答入口与全部来源路由 |
| 3 | [Service](./internal/service/service.go) | 会话准备、任务提交、授权与执行 |
| 4 | [Engine](./internal/sqlagent/engine.go) | 语境构建、作用域和执行前校验 |
| 5 | [工具循环](./internal/sqlagent/loop.go) | 动作、工具反馈、预算与修正 |
| 6 | [证据评测](./internal/sqlagent/judge.go) / [SQL 复核](./internal/sqlagent/sql_review.go) | 结构化规则与实际 SQL 业务检查 |
| 7 | [SQL Guard](./internal/sqlagent/guard.go) / [成本策略](./internal/dbpolicy/policy.go) | 确定性防护 |
| 8 | [Runtime](./internal/runtime/runtime.go) / [MCP](./internal/mcpdb/client.go) | 外部模型与数据库调用 |
| 9 | [状态存储](./internal/service/store.go) / [会话](./internal/service/memory.go) / [案例](./internal/service/examples.go) | 持久化、恢复与反馈闭环 |
| 10 | [评测入口](./cmd/eval/main.go) | 离线判据、独立指标与回归 |

## 常见问题

| 现象 | 排查方向 |
| --- | --- |
| 能登录但不能查询 | 检查模型与评测配置、数据库连接、有效目录及角色授权；工作区可用不代表查询依赖就绪 |
| `JUDGE_API_KEY` 未配置 | 在本项目 `.env` 中填写评测密钥；不要把模型密钥或应用 API 令牌混用 |
| 没有授权表 | 导出目录默认拒绝访问，审核对应表的 `allowed_roles`；检查当前连接及角色 |
| `catalog` 提示文件已存在 | 改用新的 `-out` 路径，审核后再切换；命令不会覆盖旧文件 |
| Node / npm / MCP 初始化失败 | 检查 PATH、固定包下载网络及 Node 版本；离线部署可设置 `MCP_ENTRY` |
| 成本超限或请求缩小范围 | 检查 EXPLAIN 估算、索引和资源上限；调整业务范围需要明确业务确认 |
| 会话不存在、过期或审批失效 | 检查身份、来源、24 小时会话窗口、15 分钟默认审批 TTL 及策略变化 |
| 历史回答没有结果表 | 历史恢复只展示会话摘要；再次提问可复用 10 分钟内的有效结果，或点击“重新查询”获取最新结果 |
| 返回 `unavailable` | 检查服务端轨迹、模型调用、目录读取、预算及数据库状态，不将服务失败当成业务无记录 |
| Docker 无法连接宿主机 MySQL | 容器回环地址不是宿主机，检查地址、数据库监听与账号允许的连接来源 |
| 配置改了未生效 | 检查进程环境变量优先级；本地重启，Compose 更新环境需重建容器 |
| 状态目录被占用 | 已有实例持有文件锁；一个状态目录只允许一个服务实例 |

## 当前限制

- 当前只支持 MySQL；模型协议为 Chat Completions 兼容接口，其他原生协议需适配。
- SQL 范围为单层 SELECT，支持受控聚合、筛选、分组、排序，以及最多四个显式带等值关联的 JOIN。
- 不支持写操作、CTE、子查询、UNION、跨库查询、用户变量及危险或未授权函数；不支持无约束的任意 SQL。
- 多数据源通过授权目录选择一个来源，没有跨实例联邦查询。
- 尚无通用行级租户隔离或跨实例状态协调。
- Agent 已有多轮会话记忆、持久化结果记忆与跨会话案例记忆；尚无独立的跨会话用户偏好记忆，例如常用币种、默认时间范围或展示偏好的长期保存与自动应用，详见“已实现的 Agent 记忆”。
- 模型证据检查与独立 SQL 复核可能误判；有限的问题范围校验不是通用语义等价证明。
- 在线评分、召回命中和单元测试通过都不能代替真实业务标准答案验收。
- 问题、授权 Schema、知识和案例会按需发送给配置的模型；开启结果分析还会发送受限结果样本。
- 返回大整数超过 JavaScript 安全范围时，HTTP 将其表示为完整十进制字符串；客户端应保留该表示。

## 更多文档与许可证

- [架构与完整链路](./ARCHITECTURE.md)
- [自动回答与证据分流](./CONFIDENCE_ROUTING.md)
- [独立证据评测协议](./RETRIEVAL_JUDGE.md)
- [监测与混合检索](./OBSERVABILITY_RETRIEVAL.md)
- [优化记录](./OPTIMIZATION_RESULTS.md)
- [结果记忆机制](./RESULT_MEMORY.md)
- [测试与验证](./VALIDATION.md)

专题文档保留部分历史设计与实验记录；涉及参数和行为时，以当前源码及 `.env.example` 为准。

项目沿用 [Apache License 2.0](./LICENSE)。
