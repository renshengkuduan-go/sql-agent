# 扩展复杂场景评测库

扩展套件名为 `extended`，与原五库 `base` 套件分开。新增数据全部为固定合成值，不包含真实人员、借贷或设备信息。

| 数据库 | 基础表 / 视图 | 行数 | 主要难点 |
|---|---:|---:|---|
| `sqlagent_lab_v2_procurement` | 6 / 2 | 1,975 | 两侧一对多、拆分收货、负数退货、作废发票、反连接、重名、自然月边界、空集 SUM |
| `sqlagent_lab_v2_lending` | 6 / 2 | 1,914 | 多对多核销、失败和冲销、部分还本付息、到期当天边界、历史快照、同名借款人 |
| `sqlagent_lab_v2_telemetry` | 6 / 2 | 5,078 | 重复投递、迟到事件、UTC 与夏令时回拨、Wh/kWh、NULL 与实测零、历史费率、超大整数 |

合计新增 18 张基础表、6 个视图、8,967 行。原五库保留；两个实例共 8 个业务库、59 张基础表、11 个视图、46,381 行。视图为已审核的计算口径，查询仍受只读账号、SQL AST、EXPLAIN、行数与执行次数限制，不放开子查询、CTE 或跨库 SQL。

## 隔离测试环境

扩展套件使用 `mysql:8.4` Docker 镜像创建隔离实例，默认环境约定如下：

- 容器及卷：`sql-agent-extended-mysql-v2`。
- MySQL：`127.0.0.1:13316`，只绑定回环地址。
- 独立评测页面：`http://127.0.0.1:8083`。
- 默认应用页面：`http://127.0.0.1:8081`。
- 新实例使用随机凭据；应用账号 `go_agent_lab_reader` 只获三个新库的 `SELECT, SHOW VIEW`，不使用管理员执行查询。
- 私有配置位于 `data/testlab-v2/.env.lab`。请自行配置模型和向量服务；LangSmith 项目与 Qdrant collection 分别使用 `sql-agent-extended-v2` 和 `sql_agent_extended_v2`，与其他测试环境隔离。

扩展测试使用独立配置和数据库实例。新库默认注册到评测页面的 admin 账号；这里的 admin 是应用权限，不代表它持有 MySQL root 凭据。

## 造数与标准答案

`internal/testlab/extended*.go` 和 `internal/testlab/schema/` 保存建表与确定性造数程序。每个新库有 12 条结果查询、3 条应澄清问题、2 条无授权角色用例，共 51 条。另冻结 9 条未用于本轮调优的查询保留题。网页入口单独测 16 条问题；历史记忆使用 24 个审核模式、18 个标注问题，分别跑关键词和混合召回。

36 条主查询均有两条独立核对路径：参考 SQL 在 MySQL 中执行，Go 程序在造数时用整数分/定点数计算预期结果。只有两者一致才导出 `cases.json`。模型查询与固定 `expected_result` 比较，不通过重复执行同一段错误参考逻辑来得到“正确”。这也避免了参考查询和生成查询都被同一个 Node 驱动舍入而误判为一致。

每库另有 6 项数据检查，共 18 项，包括订单金额等于明细、净收货上下界、还款等于核销、本金余额非负、已结清余额为零、重复事件一致、每条日用量恰好命中一个历史费率等。已通过应用只读账号复核。

## 复现

```powershell
# 已有独立环境的只读复核
go run ./cmd/seedlab -suite extended -verify -env data/testlab-v2/.env.lab -out data/testlab-v2/reader-verification

# 指定单库做真实模型结果评测
go run ./cmd/eval -env data/testlab-v2/.env.lab -execute -judge on -retrieval-mode hybrid -database sqlagent_lab_v2_lending -catalog data/testlab-v2/sqlagent_lab_v2_lending/catalog.json -dataset data/testlab-v2/sqlagent_lab_v2_lending/cases.json -at 2026-11-27T12:00:00+08:00 -out data/evaluations/new-run/lending.json

# 全库网页链路；必须使用未存在的报告目录
node scripts/extended-online-eval.cjs data/evaluations/new-online-run
```

在全新本机创建独立容器时，先构建 `data/testlab-v2/seedlab.exe`，再运行 `go run ./scripts/prepare-extended-lab.go`。脚本遇到已有配置或同名容器会停止，不覆盖凭据和数据。若使用自己的 MySQL，可运行 `seedlab -suite extended -apply`；目标库已存在会在 DDL 前拒绝。可用 `scripts/create-test-databases.ps1 -Suite extended` 在本地隐藏输入管理员凭据。

## 解释评测结果

SQL 结果、选表、澄清判断、无授权角色拦截、记忆命中与网页端到端结果分别统计。最终评测策略 `result-independent-of-selection-v2` 不再把“使用了另一组授权等价表”直接当作 SQL 错误：选表仍按标注单独计分，SQL 必须实际执行且与标准答案匹配。

初版题目中“到货日期”可能被理解为实际收货日，而参考答案想表达约定到货日；另有“同名实体余额”可能被安全地按 ID 分别列出，未必必须追问。这些标注问题在报告中单独说明，原输入与失败都保留，不事后删除来抬高准确率。小样本、合成数据和经过针对性优化的测试集不能代表生产正确率；保留集与原五库回归另列。

正式报告和所有中间轮次位于 `data/evaluations/extended-20261127-*`。超大整数传输的无模型复现脚本是 `scripts/probe-lab-precision.go`；页面将超出 JavaScript 安全范围的整数作为完整十进制字符串返回，内部 SQL 结果比较仍保留精确数字类型。
