# SQL Agent 组件完整性检查

> 本文保留整改前的审计记录，以下结论对应改造前版本。最新代码已经补入受控 ReAct、原生工具调用、有预算的循环、会话上下文、数据源审批绑定及成本检查，当前情况见 [OPTIMIZATION.md](OPTIMIZATION.md)。

检查日期：2026-11-25。范围为本目录的独立 `sql-agent` 模块，不包含父项目的 Eino 编排或其他聊天功能。

结论：按 ReAct、Memory、模型 Function Calling、Agent Loop、State Management 和安全模块六项标准，目前尚不齐全。当前实现是带人工审批和持久化状态的 SQL 查询工作流，已经具备实际查询所需的基础边界。长期记忆与 ReAct 属于按产品目标选择的能力，并非每个 SQL 查询产品都必须具备；但当前不能宣称已实现这些能力。

## 六项检查结果

| 组件 | 判定 | 已有实现 | 主要缺口 |
|---|---|---|---|
| ReAct | 未实现自主 ReAct | 选表、生成 SQL、执行、整理答案分为固定阶段 | 无根据工具观察结果自主选择下一动作、修正 SQL 并继续推理的机制 |
| Memory | 有限任务上下文 | 保存原问题、计划、SQL；补充需求时拼接此前问题与本次补充 | 无会话消息历史、跨查询上下文、历史结果引用、摘要压缩或用户偏好记忆 |
| Function Calling | 工具执行已具备，模型原生调用未实现 | 服务端发现 MCP 工具并固定调用 `mysql_query` | 模型请求无 `tools`/`tool_choice`，响应不处理 `tool_calls`，无工具消息回传与模型动作分发 |
| Agent Loop | 未实现自主循环 | 有准备、审批、拒绝、补充和执行状态流转 | 无模型驱动的循环控制、步数/工具次数/Token 预算、观察结果与重规划、重复动作检测 |
| State Management | 单实例任务状态较完整 | 任务归属、过期、JSON 持久化、操作系统锁、并发领取执行权、重启恢复和不确定执行阻断 | 无共享数据库状态、跨实例并发协调、模型步骤中途恢复；结果行不保存，不支持历史结果重放 |
| 安全模块 | 基础能力已实现，仍有明确缺口 | 身份认证、角色与表/字段授权、AST 防护、人工审批、执行前复核、超时与行数限制、轨迹 | 审批未绑定数据库目标；缺少成本控制、限流、行级隔离和结果脱敏；不保证数据库侧超时终止 |

## 代码依据

- [internal/sqlagent/engine.go](internal/sqlagent/engine.go)：`Prepare` 固定执行选表和生成 SQL，失败后返回；`Execute` 单次执行，未形成观察与重规划循环。
- [internal/model/client.go](internal/model/client.go)：每次仅构造 system/user 两条消息，发送文本 completion，仅读取 `message.content`。结构化选表 JSON 不是模型原生 Function Calling。
- [internal/mcpdb/client.go](internal/mcpdb/client.go)：`ListTools` 发现能力后，由 Go 代码固定选择 `mysql_query` 调用。MCP 工具调用与模型原生 Function Calling 是两个层次。
- [internal/service/service.go](internal/service/service.go)：`Refine` 拼接原问题和用户补充，重新准备查询；没有把此前助手的澄清问题、对话消息或结果作为完整会话传给模型。例如只回答“前一个”时，模型可能缺少该回答所指的澄清选项。
- [internal/service/store.go](internal/service/store.go)：任务记录与操作系统文件锁支持同一状态目录的单实例持久化审批；重启时将未确定执行结果的任务标记为中断。
- [internal/sqlagent/guard.go](internal/sqlagent/guard.go)、[internal/sqlagent/catalog.go](internal/sqlagent/catalog.go)、[internal/identity/keys.go](internal/identity/keys.go)：分别负责 SQL 约束、表/字段授权及令牌身份校验。

## 实际校验

执行并通过：

```powershell
go test -count=1 -cover -p 1 -timeout 90s ./...
go vet ./...
```

当前测试覆盖 SQL 写操作与危险函数拒绝、未授权表/字段、歧义追问、审批前不执行、角色/目录/模型配置变化失效、审批归属与过期、并发防重、拒绝/补充、重启恢复以及执行结果和评测比较。

| 包 | 本次语句覆盖率 |
|---|---:|
| `internal/identity` | 88.9% |
| `internal/model` | 90.5% |
| `internal/httpapi` | 75.0% |
| `internal/service` | 75.9% |
| `internal/sqlagent` | 75.3% |
| `internal/mcpdb` | 23.1% |
| `internal/bootstrap` | 51.5% |

`internal/config`、`internal/runtime` 和各 CLI 入口没有被本次包测试覆盖。覆盖率衡量执行到的语句，不能证明所有权限边界与失败路径都正确。

此外执行了以下定向检查；诊断过程未打印密钥、账号、连接串或原始授权文本：

1. 创建两个运行配置，仅改变第二个配置的数据库名，保持模型、目录、限制等不变；第一个引擎准备的审批仍被第二个引擎接受。执行器为固定响应的模拟函数，没有向任何目标数据库执行该查询。
2. 仅对 SQL AST 调用 `GuardSQL`，确认 `SELECT a.id FROM orders a JOIN orders b ON 1=1` 可通过，并被附加 LIMIT。没有实际执行此查询。
3. 对当前业务库执行只读元数据检查 `SHOW GRANTS FOR CURRENT_USER()` 和 `SELECT CURRENT_ROLE()`：匹配到 3 项 SELECT/SHOW VIEW/USAGE 类直接授权，未匹配到所检查的写入或管理权限，无角色授权语句，无当前激活角色。这支持当前账号的只读配置，不能代替未来环境的权限复核或完整数据库安全审计。

本次没有重新调用真实外部模型，也没有验证真实模型推理质量。上次真实模型回归受 Qwen `Arrearage` 错误阻塞，详情见 [VALIDATION.md](VALIDATION.md)。

## 需要优先处理的问题

### P1：审批没有绑定目标数据库

[internal/runtime/runtime.go](internal/runtime/runtime.go) 的模型版本只包含接口类型、URL 和模型名；[internal/sqlagent/engine.go](internal/sqlagent/engine.go) 的配置指纹只覆盖 Prompt、模型版本、行数、超时和时区，不包含数据库目标。

如果在审批有效期内修改业务库配置并重启，同时保留审批目录和相同的 Schema 目录，先前针对库 A 审阅的 SQL 可能获准在库 B 执行。现有审批不是对任意数据库的授权。

建议为数据源设置稳定身份和策略版本，将环境/数据源 ID、连接目标、数据库及执行身份等非密钥信息纳入审批绑定；数据源切换或策略变更后要求重新生成和审批。密码不应写入轨迹或审批记录。补充“切换数据库、主机和数据源身份后旧审批失效”的回归用例。

### P2：行数上限未覆盖查询成本

当前 AST 要求显式 JOIN 和 ON 条件，但没有验证条件是否形成有效关联，恒真自连接仍能通过。LIMIT 限制返回行数，无法限制扫描、排序、聚合或中间结果的成本。

建议增加查询计划检查、连接与成本策略、数据库侧执行时限，以及每个身份的并发/调用配额。模型或 MCP 请求取消不能视为数据库语句已经停止的证明。

### 安全部署还需补足的能力

- 当前没有行级租户策略、结果脱敏或发送外部模型前的数据策略。`Runtime.Answer` 会把截断后的查询结果交给配置的模型整理，需要按数据使用范围决定是否允许、脱敏或关闭该步骤。
- HTTP 请求有大小和超时限制，但没有按身份的速率限制、模型费用预算或全局并发上限。
- 提示词将问题、元数据和结果标记为数据，AST 与权限提供了执行约束；这不能证明自然语言总结完全免受提示注入或事实错误影响，当前评测也未覆盖总结忠实度。
- 轨迹保存问题和 SQL，应制定访问控制与保留策略；当前文件轨迹不是不可篡改的审计存储。

## 补齐顺序建议

1. 修复数据库目标的审批绑定，补充对应回归；完善查询成本和调用配额策略。
2. 引入工具定义、参数验证、受控分发及工具观察结果，使模型原生 Function Calling 可以工作。每次工具执行仍必须经过现有授权与 SQL 防护。
3. 在此基础上实现有步数、时间、工具次数和费用预算的 Agent Loop；按观察结果选择下一步，组成 ReAct。记录动作与简短依据即可，不要求保存隐藏思维过程。修改 SQL 后必须重新审批。
4. 增加按用户和会话隔离的短期 Memory，保存澄清对话、业务条件及适当的结果引用；再根据需求决定是否加入长期偏好记忆和摘要压缩。
5. 需要多实例部署时，将状态存储替换为带原子版本转换的共享数据库，并补充跨进程并发、中断与恢复测试。

本次提交检查报告，未改动业务运行逻辑。以上缺失能力与安全发现仍需后续实现或修复。
