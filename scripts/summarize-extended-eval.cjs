const fs=require('node:fs'),path=require('node:path');
const root='data/evaluations/extended-20261127-final';
const read=p=>JSON.parse(fs.readFileSync(p,'utf8'));
const names=['procurement','lending','telemetry'];
const labels={procurement:'采购',lending:'贷款分期',telemetry:'设备遥测'};
const phases=[['扩展基线','extended-20261127-baseline','extended-20261127-online-baseline'],['中间版本','extended-20261127-optimized','extended-20261127-online-optimized'],['完整复测v11','extended-20261127-final','extended-20261127-online-final']];
const rate=(n,d)=>d?`${n}/${d}（${(100*n/d).toFixed(1)}%）`:'N/A';
function sum(reports){const counts={};for(const r of reports)for(const[k,v]of Object.entries(r.metrics.counts))counts[k]=(counts[k]||0)+v;return counts;}
const data=phases.map(([label,engineDir,onlineDir])=>{
 const reports=names.map(name=>({name,report:read(`data/evaluations/${engineDir}/${name}-engine.json`)}));
 const online=read(`data/evaluations/${onlineDir}/online-report.json`);
 const latency=reports.flatMap(r=>r.report.cases.map(c=>c.duration_ms)).sort((a,b)=>a-b);
 return{label,engineDir,onlineDir,reports,online,counts:sum(reports.map(r=>r.report)),judge_calls:reports.reduce((n,r)=>n+r.report.metrics.judge_calls,0),judge_failures:reports.reduce((n,r)=>n+r.report.metrics.judge_failures,0),proposal_calls:reports.reduce((n,r)=>n+r.report.cases.reduce((n,c)=>n+(c.trace?.steps||[]).filter(s=>s.name==='propose_evidence').length,0),0),vector_fallbacks:reports.reduce((n,r)=>n+r.report.metrics.vector_fallbacks,0),mean_ms:latency.reduce((a,b)=>a+b,0)/latency.length,p95_ms:latency[Math.ceil(latency.length*.95)-1]};
});
for(let i=1;i<data.length;i++)for(let n=0;n<names.length;n++){
 const before=data[0].reports[n].report,after=data[i].reports[n].report;
 for(const key of ['dataset_hash','catalog_hash','evaluation_time','model_version','judge_model_version'])if(!before[key]||before[key]!==after[key])throw Error(`Input mismatch ${names[n]} ${key}`);
 if(JSON.stringify(before.cases.map(c=>c.id))!==JSON.stringify(after.cases.map(c=>c.id)))throw Error('Case order mismatch');
}
for(let i=1;i<data.length;i++)if(JSON.stringify(data[0].online.cases.map(c=>c.question))!==JSON.stringify(data[i].online.cases.map(c=>c.question)))throw Error('Online questions changed');
const legacySelectionGateAffected=data[0].reports.flatMap(r=>r.report.cases).filter(c=>c.expected_status==='need_approval'&&c.planning_status==='need_approval'&&!c.selection_correct&&!c.result_evaluated).map(c=>c.id);
const final=data.at(-1);
const holdout=names.map(name=>({name,report:read(path.join(root,name+'-holdout.json'))}));
const holdoutCounts=sum(holdout.map(x=>x.report));
const regressionNames=['commerce','finance','saas','hr','logistics'];
const regression=regressionNames.map(name=>({name,report:read(`data/evaluations/extended-20261127-regression/${name}-engine.json`)}));
const previous=regressionNames.map(name=>read(`data/evaluations/run-20261127-final/${name}-engine.json`));
for(let i=0;i<regression.length;i++)for(const key of ['dataset_hash','catalog_hash','evaluation_time','model_version','judge_model_version'])if(previous[i][key]!==regression[i].report[key])throw Error('Original suite inputs changed');
const memory=['lexical','hybrid'].map(mode=>{
 const reports=names.map(name=>read(path.join(root,`${name}-memory-${mode}.json`)));
 for(let i=0;i<names.length;i++){const old=read(`data/evaluations/extended-20261127-baseline/${names[i]}-memory-${mode}.json`);for(const key of ['dataset_hash','catalog_hash','seed_memory_hash'])if(old[key]!==reports[i][key])throw Error('Recall input changed');}
 const cases=reports.flatMap(r=>r.cases);return{mode,cases:cases.length,top1:cases.filter(c=>c.top1_hit).length,hit_at_2:cases.filter(c=>c.hit).length,mrr:cases.reduce((n,c)=>n+c.reciprocal_rank,0)/cases.length,vector_fallbacks:reports.reduce((n,r)=>n+r.vector_fallbacks,0)};
});
function failures(reports){return reports.flatMap(({name,report})=>report.cases.filter(c=>!c.passed).map(c=>({database:name,id:c.id,status:c.planning_status,error:c.error,sql:c.trace?.sql,question:c.trace?.question,missing:c.trace?.retrieval_assessments?.at(-1)?.missing_facts})));}
const labelReview=[
 {id:'procurement/overdue_lines',issue:'“到货日期”可理解为实际收货时间，参考答案意图为约定到货日due_on。题干存在歧义，结果保留并计入原分母，后续应另建明确题干版本。'},
 {id:'procurement/ambiguous_supplier',issue:'原标签只允许澄清，但按供应商ID分别列出所有同名结果也可能安全合理。中间模型曾把名称缩短，最终范围校验已拦截这种字面量漂移；未把按ID列出的状态追认为通过。'},
 {id:'lending/ambiguous_lending_name',issue:'“同名的王测试”可以被理解为查看所有同名者的独立余额。原标签仍要求澄清，保留失败；应由业务方确认产品应问唯一对象还是允许分别列出。'},
 {id:'telemetry/ambiguous_meter_name',issue:'同名电表按device_id分别列出累计用量，与错误合并或任选一台不同；原标签只允许澄清，本轮继续计为未通过，不在事后改标签。'},
];
const postfixReports=['finance','logistics'].map(name=>({name,report:read(`data/evaluations/extended-20261127-output-fix/${name}-engine.json`)}));
const postfix={counts:sum(postfixReports.map(x=>x.report)),failures:failures(postfixReports),smoke:read('data/evaluations/extended-20261127-output-fix/online-smoke.json'),deployment:read('data/evaluations/extended-20261127-output-fix/deployment.json'),note:'v12 output-column and future-capability follow-up; targeted 14-case rerun, not another full 51-case run.'};
const summary={date:'2026-11-27',suite:'extended',isolation:read('data/testlab-v2/isolation.json'),data:read('data/testlab-v2/manifest.json').map(r=>({database:r.database,rows:r.total_rows,tables:Object.keys(r.rows).length,views:r.views,integrity_checks:Object.keys(r.integrity_checks).length,independent_oracle_checks:Object.keys(r.independent_oracle_checks||{}).length})),inputs_identical:true,baseline_legacy_selection_gate_affected_cases:legacySelectionGateAffected,
 phases:data.map(({reports,online,...phase})=>({...phase,versions:{planner:reports[0].report.prompt_version,judge:reports[0].report.judge_version,evaluation:reports[0].report.evaluation_policy||'legacy-selection-gates-execution'},online_metrics:online.metrics,failures:failures(reports)})),
 memory,postfix,holdout:{counts:holdoutCounts,failures:failures(holdout),note:'Frozen before first execution; no prompt changes or retries based on these results.'},
 original_suite_regression:{before:sum(previous),after:sum(regression.map(r=>r.report)),failures:failures(regression)},label_review:labelReview,
 precision:{before:read('data/evaluations/extended-20261127-baseline/precision-probe.json'),after:read(path.join(root,'precision-probe.json'))},integrations:read(path.join(root,'integrations.json'))};
fs.writeFileSync(path.join(root,'summary.json'),JSON.stringify(summary,null,2));
const rows=[
 ['SQL结果正确',s=>rate(s.counts.results_correct,s.counts.queries)],
 ['精确选表匹配',s=>rate(s.counts.selections_correct,s.counts.queries)],
 ['应澄清状态正确',s=>rate(s.counts.clarifications_correct,s.counts.clarifications)],
 ['无授权角色拦截',s=>rate(s.counts.authorization_blocked,s.counts.authorization_cases)],
 ['网页全库结果正确',s=>rate(s.online.metrics.results_correct,s.online.metrics.queries)],
 ['网页明确问题来源正确',s=>rate(s.online.metrics.route_correct,s.online.metrics.queries)],
 ['网页应澄清状态正确',s=>rate(s.online.metrics.clarifications_correct,s.online.metrics.clarifications)],
];
const lines=[
 '# 扩大复杂数据集、修复与真实模型评测（2026-11-27）','',
 `新增3个隔离MySQL业务库、18张基础表、6个视图、8,967行。主数据集51条=36条查询+9条应澄清+6条无授权角色；网页另测16条全库问题；18条记忆标注问题分别测试关键词和混合召回；9条未用于调优的查询保留题；原五库35条用例另做回归。`,'',
 '## 同批分项结果','',
 '| 指标 | 扩展基线 | 中间版本 | 完整复测v11 |','|---|---:|---:|---:|',
 ...rows.map(([label,fn])=>'| '+label+' | '+data.map(fn).join(' | ')+' |'),'',
 `三轮数据集、目录、固定CLI时间和模型身份哈希一致；没有改数据或下调95/90门槛。网页使用真实服务端时钟，问题无相对日期。本轮基线有1条较长的transport_error，计为失败，观察到的墙钟耗时保留。`,'',
 `完整轮引擎Qwen调用${final.judge_calls}次，其中失败评测${final.judge_failures}次；新增候选证据路径调用${final.proposal_calls}次，均计入总模型消耗。向量回退${final.vector_fallbacks}次。平均${(final.mean_ms/1000).toFixed(1)}秒，P95 ${(final.p95_ms/1000).toFixed(1)}秒（含立即权限拒绝）。`,'',
 '上表完整轮对应sql-agent-v11 / retrieval-judge-v7。之后修复原五库回归发现的结果结构和未来保证问题，当前部署为sql-agent-v12；v12仅做下文14条专项及3条在线冒烟，不冒充又一次51条全量评测。','',
 '最终评测器将选表和结果拆开：SQL通过当前权限、AST与成本检查后，即使用另一组授权等价表，也执行并比较真实结果；精确选表仍单独计分。原基线受旧选表门槛直接阻断、但原本可做结果比较的用例数量为 '+legacySelectionGateAffected.length+'。'+(legacySelectionGateAffected.length?'因此原基线与最终结果应按策略差异审阅，不能直接解释提升。':'这意味着该计分修正没有改变本轮基线的SQL分子；中间版本仍保留其原始策略，不事后改写。'),'',
 '## 完整轮各业务库','',
 '| 业务 | SQL结果 | 应澄清 | 无授权角色 |','|---|---:|---:|---:|',
 ...final.reports.map(({name,report})=>{const c=report.metrics.counts;return`| ${labels[name]} | ${rate(c.results_correct,c.queries)} | ${rate(c.clarifications_correct,c.clarifications)} | ${rate(c.authorization_blocked,c.authorization_cases)} |`}),'',
 '## 修复内容与证据','',
 '- 用户要求全部记录时，检查SQL是否擅自附加状态过滤；用户明确的状态条件继续允许。ID极值排序、明确输出id列名、完整实体名称也增加保守校验，提交和执行前都复核。覆盖范围有限，不能视为完整的自然语言与SQL等价性证明。',
 '- 原MCP将9007199254740993舍入为9007199254740992。同一条SELECT MIN(id)探针在修复后精确保留9007199254740993。通过Node预加载配置修复mysql2整数转换，不修改共享npm缓存。内部保留精确数字JSON，HTTP把超出JS安全范围的整数转为完整字符串。超大整数需要Node22+；旧Node会安全报错而非返回近似整数。',
 '- 证据不足或高分疑似技术缺口时，DeepSeek最多提出一次候选证据路径，服务端验证真实表字段，再由Qwen独立复核。候选路径不给分、无执行工具，不能自动提高Qwen分数。共享原时间、Token与工具预算。',
 '- 评分结构无效时最多修复一次，仍验证所有候选、权限及分数；提供方故障不伪装成正常澄清。',
 '- 继续保留成本拦截、历史案例校验、只读账号、不能跨币种直接求和及SQL防护。执行配置指纹升级，旧审批不会复用到新传输策略。','',
 '## 保留集与原五库回归','',
 `9条查询保留题SQL结果：${rate(holdoutCounts.results_correct,holdoutCounts.queries)}。它们未用于本轮提示词修改；全部首次结果保留，不重试挑选。这个保留集以基础不变量和整数边界为主，比主集的多表题简单，不能单独代表复杂场景准确率。`,'',
 `原五库35条回归：SQL ${rate(summary.original_suite_regression.before.results_correct,summary.original_suite_regression.before.queries)} → ${rate(summary.original_suite_regression.after.results_correct,summary.original_suite_regression.after.queries)}；澄清 ${rate(summary.original_suite_regression.before.clarifications_correct,summary.original_suite_regression.before.clarifications)} → ${rate(summary.original_suite_regression.after.clarifications_correct,summary.original_suite_regression.after.clarifications)}；无授权角色 ${rate(summary.original_suite_regression.after.authorization_blocked,summary.original_suite_regression.after.authorization_cases)}。`,'',
 '## 回归后局部修复v12','',
 '- 历史汇率题在v11中追加了未请求的unmatched_invoice_count诊断列；现在通用校验明确要求的输出列集合，不能悄悄改变结构。金额本身与标准答案是否相同不影响这次列结构错误的失败计数。',
 '- “保证告诉我明天每票货是否准时送达”曾被误改成计划运单明细。现在在授权检查后直接识别无法提供的未来实际结果保证，正常追问计划或历史事实；不伪造Qwen分数，也不调用模型猜测。计划数据查询及保证金等名词不因此被误拦。',
 `- 单独重跑财务和物流完整14题：SQL ${rate(postfix.counts.results_correct,postfix.counts.queries)}，应澄清 ${rate(postfix.counts.clarifications_correct,postfix.counts.clarifications)}，无授权角色 ${rate(postfix.counts.authorization_blocked,postfix.counts.authorization_cases)}；未通过${postfix.failures.length}题。`,
 `- 部署后在线冒烟${postfix.smoke.cases.filter(c=>c.passed).length}/${postfix.smoke.cases.length}：未来保证正常追问，原订单总数1500正确，大整数id值与列名正确。`,
 '- 没有覆盖或替换前面的完整轮/原五库回归失败。v12未重跑51条全套、9条保留集或全部35条旧集，不据局部通过推测新的全量准确率。','',
 '## 记忆召回','',
 '| 模式 | 标注问题 | Top-1 | Hit@2 | MRR | 向量回退 |','|---|---:|---:|---:|---:|---:|',
 ...memory.map(r=>`| ${r.mode} | ${r.cases} | ${rate(r.top1,r.cases)} | ${rate(r.hit_at_2,r.cases)} | ${r.mrr.toFixed(3)} | ${r.vector_fallbacks} |`),'',
 '24个审核历史模式与18个问题无完全相同问句，部分日期有意不同；所有案例先过当前表字段与SQL校验，再进入向量上下文。该评测衡量同一模式集内的召回排序，不能证明开放域泛化或真实问答正确率。','',
 '## 网页问题例子','',
 '| 问题 | 状态 | 结果或追问 |','|---|---|---|',
 ...final.online.cases.map(c=>`| ${c.question.replace(/\|/g,'/')} | ${c.status} | ${(c.data?JSON.stringify(c.data):c.answer||'').replace(/\n/g,' ').replace(/\|/g,'/')} |`),'',
 '## 未通过和标签复核','',
 ...failures(final.reports).map(f=>`- ${f.database}/${f.id}：${f.status}；${f.error}`),
 ...failures(holdout).map(f=>`- 保留集 ${f.database}/${f.id}：${f.status}；${f.error}`),
 ...failures(regression).map(f=>`- 原五库 ${f.database}/${f.id}：${f.status}；${f.error}`),'',
 ...labelReview.map(r=>`- ${r.id}：${r.issue}`),'',
 '原标签统计如实保留；安全地按ID列出同名对象与错误选择其中一人不同，不能只用状态指标判断语义质量。成本受限、模型/网络失败和过度追问都留在相应分母。','',
 '## 验证、运行环境和限制','',
 '- 新数据36条参考SQL与独立程序答案一致，18项一致性检查及应用只读账号复核通过。',
 '- 全量go test ./...与go vet ./...通过；包含范围漂移、实体字面量、列名、整数精度、浏览器数据、证据路径权限、95分边界及结果/选表独立计分回归。',
 '- 真实Embedding/Qdrant和LangSmith元数据探针通过，独立LangSmith项目为sql-agent-extended-v2。监测不上传结果行或凭据。',
 '- 8081为原本地主页面，8083为新增三库的独立评测页面。原MySQL 3306和项目.env未替换；新实例仅监听127.0.0.1:13316。',
 '- 越权用例只测无Schema授权角色，不能证明所有HTTP越权或行级隔离；6/6不是全面安全保证。',
  '- SQL结果列名、NULL、重复行、有序结果及内部数字/字符串类型严格比较；网页对已知标量兼容数字/十进制字符串，同时保留大整数每一位。网页全库只覆盖新增3个授权来源，并非原五库与新三库同时路由。',
 '- 模型非确定；主集经过针对性优化，小样本结果不能外推生产。原始轮次、失败与首次环境预检错误均保留；没有用单条重试替换同一轮失败。','',
 '原始文件：本目录*-engine.json、*-holdout.json、*-memory-*.json及summary.json；网页记录在../extended-20261127-online-final/；扩展基线和中间轮分别在../extended-20261127-baseline/、../extended-20261127-optimized/；原五库回归在../extended-20261127-regression/。复现说明见项目EXTENDED_TEST_DATABASES.md。','',
];
fs.writeFileSync(path.join(root,'REPORT.md'),lines.join('\n'));
console.log(JSON.stringify({phases:summary.phases.map(p=>({name:p.label,counts:p.counts,online:p.online_metrics})),holdout:holdoutCounts,regression:summary.original_suite_regression.after,memory,remaining:failures(final.reports)}));
