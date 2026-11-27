# 测试与验证

本项目包含单元测试、HTTP 链路测试、离线评测及可选的真实 MySQL／模型集成检查。固定响应测试验证程序行为；模型生成质量需要通过业务标准答案单独评测。

## 常规检查

在项目根目录运行：

```powershell
go test ./...
go vet ./...
go build ./...
node --check internal/httpapi/web/app.js
node --test scripts/evaluation-oracles.test.cjs
```

2026-11-27 的最近一轮检查通过完整 `go test ./...`、前端 JavaScript 语法检查和 JavaScript 判据测试。该轮清除了外部集成开关和真实服务配置，使用测试夹具及临时目录，未调用真实模型或业务数据库。

历史验证还覆盖 Windows 服务构建、Linux 无 CGO 交叉构建与 Compose 配置检查；这些是对应版本的验证记录，不代表每次修改都重新执行全部部署检查。

## 身份、权限与状态

自动化测试覆盖：

- bcrypt 密码、初始化重试、登录、退出、会话过期、CSRF 与跨站登录拒绝。
- 管理员权限、账号停用、密码重置后旧会话撤销，以及最后一个管理员保护。
- Agent 使用权、表字段授权、角色降级、目录变更和私人连接隔离。
- 审批过期、并发领取、重复审批阻断、进程重启与不确定执行恢复。
- 业务澄清、会话续问、来源定位、无匹配与不可用状态，以及自动接口隐藏 SQL 和内部复核信息。

## 结果记忆

[结果记忆测试](./internal/service/result_memory_test.go)和 [HTTP 自动回答测试](./internal/httpapi/answers_test.go)覆盖：

- 结果持久化与服务重启后恢复。
- 10 分钟固定过期边界，命中不续期，未来时间保护。
- 用户、角色、数据策略和业务上下文隔离。
- 记忆文件损坏、结果过大与无效原查询。
- 模型和数据库离线时直接返回有效记忆。
- 新会话、原会话连续命中与 SSE 返回。
- 强制重新查询、过期重新执行，以及错误反馈后阻止复用。

## 数据集离线校验

```powershell
go run ./cmd/eval -validate -catalog config/sql_agent.example.json -dataset testdata/sqlagent/cases.json
```

该命令校验数据集格式、目录与参考 SQL，不执行数据库查询，也不测量真实模型准确率。

## 真实依赖与模型评测

完成自己的 `.env`、模型密钥、数据库及目录授权配置后，可执行：

```powershell
go run ./cmd/server -check
go run ./cmd/server -check-model
go run ./cmd/server -check-judge-model
```

真实 MySQL 工具循环集成测试需要显式启用 `SQL_AGENT_INTEGRATION=1` 并准备相应数据库环境。该类测试使用固定模型响应验证原生工具协议、澄清承接、SQL 修正、EXPLAIN、MCP 只读执行与案例召回；它不能替代外部模型结果准确率评测。

真实模型评测需要可用的供应商账号、模型配额和测试数据库。执行方式、指标定义及基础与扩展数据集见 [README](./README.md)、[基础测试库](./TEST_DATABASES.md)和[扩展测试库](./EXTENDED_TEST_DATABASES.md)。SQL 结果正确率、澄清判断、越权拦截及记忆召回应分别统计。

配置、账号、连接、结果记忆及评测输出保存在本地忽略路径中。请自行填写服务凭据，不要提交 `.env`、私有连接文件或 `data/`。
