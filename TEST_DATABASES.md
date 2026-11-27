# 复杂场景测试数据库

2026-11-27 新增采购、贷款分期和设备遥测三库的扩展套件，共8,967行、51条主用例、9条查询保留题，使用独立MySQL实例。详见 [扩展测试库](./EXTENDED_TEST_DATABASES.md)。下文继续说明原五库。

建库工具固定在当前 `.env` 指定的 MySQL 实例创建以下 5 个独立库。所有姓名、邮箱、金额、订单及事件均为合成数据，日期固定在 2024–2027 年以覆盖历史和未来边界，不随执行当天漂移。

| 数据库 | 基础表 / 视图 | 覆盖场景 |
| --- | --- | --- |
| `sqlagent_lab_commerce` | 8 / 1 | 订单明细、拆分支付、失败重试、部分/全额退款、游客、软删除、重复名称、三币种、一对多汇总放大 |
| `sqlagent_lab_finance` | 9 / 1 | 精确小数、借贷平衡、草稿和入账分录、冲销、发票、收款与核销多对多、未核销余额、历史汇率 |
| `sqlagent_lab_saas` | 8 / 1 | 用户跨组织成员关系、月付/年付、订阅升级和取消、历史 MRR 快照、重复/迟到事件、匿名事件、JSON 属性 |
| `sqlagent_lab_hr` | 8 / 1 | 多层部门、上下级自连接、重名员工、调岗与调薪有效期、多币种薪资、项目超配、跨日考勤、夏令时、漏打卡 |
| `sqlagent_lab_logistics` | 8 / 1 | 国际仓库、拆包和部分交付、准时边界、重复扫描、乱序入库、多条异常、缺失理赔金额、库存流水与过期批次 |

合计 41 张基础表和 5 个视图。视图用于把多侧数据先聚合再关联，减少重复统计，并使当前 SQL Agent 可以通过单层 SELECT 查询部分复杂业务结果。它们不改变当前禁止 CTE、子查询、UNION、跨库访问和最多四个 JOIN 的防护边界。递归组织树、任意复杂 SQL 和行级租户隔离仍不属于已实现能力。

## 本地创建

应用只读连接没有建库权限。使用管理员只负责建库、造数以及向应用现有账号授予这五个新库的 `SELECT, SHOW VIEW`；应用连接仍使用原只读账号。工具不会修改应用 `.env` 中的默认业务库或已有业务数据。任何目标名称已存在时，`-apply` 在执行 DDL 前停止；失败产生的部分新库会保留供检查，不自动删除。

在项目根目录执行：

```powershell
# 只读检查目标实例和库名称
go run ./cmd/seedlab
# 构建后打开本地交互脚本，密码隐藏输入，不保存在文件或命令行参数中
go build -o data/testlab/seedlab.exe ./cmd/seedlab
powershell -ExecutionPolicy Bypass -File scripts/create-test-databases.ps1
```

也可由受控本地进程设置 `SQL_LAB_ADMIN_USER` 和 `SQL_LAB_ADMIN_PASSWORD` 后执行 `go run ./cmd/seedlab -apply`。不要把密码写入脚本、聊天或命令历史。默认将新连接注册为 SQL Agent 网页账号 `admin` 的个人连接，名称以“测试 ·”开头；`-owner` 可指定另一个已启用管理员账号，`-owner ''` 可跳过连接注册。

建库前请自行准备具有所需权限的 MySQL 管理员账号；应用查询继续使用只读账号。

## 数据验证与评测

建库后自动校验订单与明细金额、支付退款口径、租户一致性、借贷平衡、核销金额与币种、冲销日期、去重事件、人员有效期、库存和包裹重量等业务不变量，同时确认边界样本确实存在。每库准备 4 条可执行参考 SQL、2 个需追问的问题和 1 个无授权角色用例，共 35 个评测用例。参考 SQL 会实际执行并记录结果，模型准确率需另行运行评测才能得到。

输出目录默认是 `data/testlab/`，包含：

- `manifest.json`：所有库的行数、业务检查、参考结果和连接 ID。
- `<数据库名>/catalog.json`：含字段注释及业务规则的审核目录。
- `<数据库名>/cases.json`：与该库匹配的评测集。
- `<数据库名>/verification.json`：该库的数据验证结果。
- `setup-status.json` / `setup.log`：本地初始化状态和不含密码的执行日志。

```powershell
# 使用应用只读账号重新检查已创建的数据，不执行造数
go run ./cmd/seedlab -verify
# 示例：评测电商库；-database 只切换本次评测，不改 .env
go run ./cmd/eval -execute -judge on -database sqlagent_lab_commerce -catalog data/testlab/sqlagent_lab_commerce/catalog.json -dataset data/testlab/sqlagent_lab_commerce/cases.json -at 2026-11-26T12:00:00+08:00 -out data/evaluations/commerce-lab.json
```

外汇汇率是合成值。MRR 历史快照是给定测试事实，不应用当前订阅状态重新猜测历史。金额按币种分组；时间字段遵循字段注释，未知业务信息应追问。`tenant_id` 和 `organization_id` 仅是数据维度，不代表应用已经实现行级数据隔离。

2026-11-27 已使用真实 DeepSeek、Qwen 与 Embedding/Qdrant 完成五库 35 条引擎用例，另测 8 条网页全库自动回答和 3 条标注案例的双模式召回。首轮结果与失败均保留，独立指标、问题示例和复现方式见 评测报告（按需运行评测生成）。

同批用例的修复前、中间版本及最终完整复测见 对比报告（按需运行评测生成）。最终SQL结果18/20、澄清10/10、无授权角色拦截5/5；网页结果4/5。成本受限和误澄清仍计失败；只读复核确认5库的37,414行及参考结果保持一致。
