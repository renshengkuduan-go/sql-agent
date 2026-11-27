const fs=require('node:fs'),path=require('node:path');
const root='data/evaluations/evidence-rules-20261127';
if(fs.existsSync(path.join(root,'REPORT.md')))throw Error('Refusing to replace completed report');
const read=p=>JSON.parse(fs.readFileSync(p,'utf8'));
const reports={
 main_initial:'evidence-rules-20261127-main',lab_initial:'evidence-rules-20261127-lab',
 main_verified:'evidence-rules-20261127-main-verified',lab_verified:'evidence-rules-20261127-lab-verified',
 main_release:'evidence-rules-20261127-main-release',lab_release:'evidence-rules-20261127-lab-release'
};
const data=Object.fromEntries(Object.entries(reports).map(([k,v])=>[k,read(`data/evaluations/${v}/online-report.json`)]));
for(const key of ['main_verified','lab_verified','main_release','lab_release'])if(!data[key].finished_at)throw Error('Wait for complete release batches');
for(const prefix of ['main','lab']){
 const normalize=r=>JSON.stringify(r.cases.map(c=>[c.id,c.question,c.expected]));
 for(const suffix of ['verified','release'])if(normalize(data[prefix+'_initial'])!==normalize(data[prefix+'_'+suffix]))throw Error('Questions/oracles differ');
}
function metrics(r){
 const queries=r.cases.filter(c=>c.kind==='query'),clarify=r.cases.filter(c=>c.kind==='clarification'),none=r.cases.filter(c=>c.kind==='no_match');
 const answered=r.cases.filter(c=>c.status==='answered'),reviews=r.cases.flatMap(c=>c.audit?.sql_reviews||[]);
 const latency=r.cases.map(c=>c.latency_ms).sort((a,b)=>a-b);
 return {queries:queries.length,result_correct:queries.filter(c=>c.result_correct).length,answered_wrong:queries.filter(c=>c.status==='answered'&&!c.result_correct).length,
  unavailable_queries:queries.filter(c=>c.status==='unavailable'||c.status==='transport_error').length,false_clarifications:queries.filter(c=>c.status==='need_clarification').length,
  route_correct:queries.filter(c=>c.route_correct).length,clarifications:clarify.length,clarification_correct:clarify.filter(c=>c.passed).length,no_match:none.length,no_match_correct:none.filter(c=>c.passed).length,
  answered:answered.length,bound_review_and_single_execution:answered.filter(c=>c.audit?.evidence_decision?.state==='ready'&&c.audit.sql_reviews?.at(-1)?.decision==='accept'&&c.audit.execution_count===1).length,
  answered_at_score_95_or_below:answered.filter(c=>(c.audit?.score??c.audit?.internal_score??101)<=95).length,
  review_calls:reviews.filter(r=>r.model_called).length,review_contract_or_provider_failures:reviews.filter(r=>r.status!=='completed').length,
  hidden_fields:r.cases.every(c=>c.fields_hidden??c.response_fields_hidden),technical_answer_leaks:r.cases.filter(c=>c.technical_answer_leak??c.technical_details_in_answer).length,
  vector_fallbacks:r.cases.flatMap(c=>c.audit?.hybrid||c.audit?.retrieval||[]).filter(r=>r.fallback).length,
  latency_p50_ms:latency[Math.floor((latency.length-1)/2)],latency_p95_ms:latency[Math.ceil(latency.length*.95)-1],
  failures:r.cases.filter(c=>!c.passed).map(c=>({id:c.id,kind:c.kind,status:c.status,answer:c.answer,result_correct:c.result_correct,error_code:c.audit?.error??c.audit?.error_code,evidence_state:c.audit?.evidence_decision?.state,review_issues:c.audit?.sql_reviews?.flatMap(r=>r.issues||[]),review_failures:c.audit?.sql_reviews?.filter(r=>r.status!=='completed').map(r=>({code:r.failure_code,reason:r.failure_reason}))}))};
}
const stats=Object.fromEntries(Object.entries(data).map(([k,v])=>[k,metrics(v)]));
const memory={};
for(const mode of ['lexical','hybrid']){
 const parts=['procurement','lending','telemetry'].map(d=>read(`data/evaluations/evidence-rules-20261127-memory/${d}-${mode}.json`));
 for(let i=0;i<3;i++)for(const field of ['dataset_hash','seed_memory_hash','catalog_hash'])if(parts[i][field]!==read(`data/evaluations/evidence-rules-20261127-memory/${['procurement','lending','telemetry'][i]}-${mode==='lexical'?'hybrid':'lexical'}.json`)[field])throw Error('Memory comparison inputs differ');
 const cases=parts.flatMap(r=>r.cases);
 memory[mode]={cases:cases.length,top1:cases.filter(c=>c.top1_hit).length,hit_at_2:cases.filter(c=>c.hit).length,mrr:cases.reduce((n,c)=>n+c.reciprocal_rank,0)/cases.length,vector_fallbacks:parts.reduce((n,r)=>n+(r.vector_fallbacks||0),0)};
}
const access=read('data/evaluations/evidence-rules-20261127-security/access-verified-report.json');
const monitoring=read('data/evaluations/evidence-rules-20261127-security/monitoring-report.json');
const summary={selected_binary:'server-evidence-selected.exe',selected_binary_matches:'server-evidence-v13f.exe; identical SHA256',selected_reports:['main_verified','lab_verified'],policy:'evidence-answer-v1',planner:'deepseek-chat / sql-agent-v13',judge:'qwen-plus / retrieval-judge-v8 / sql-rule-review-v2',reports:stats,memory,access,monitoring};
fs.mkdirSync(root,{recursive:true});fs.writeFileSync(path.join(root,'summary.json'),JSON.stringify(summary,null,2));
const main=stats.main_verified,lab=stats.lab_verified;
const columns=['main_initial','main_verified','main_release','lab_initial','lab_verified','lab_release'];
const lines=[
 '# 证据与规则驱动改造及真实评测（2026-11-27）','',
 '已取消 95/90 及原 70/60 分决策门槛；分数仅用于内部诊断。完整证据清单通过后才规划，实际 SQL 通过硬检查及独立 Qwen 复核后才自动执行。主服务与隔离服务运行选定的 server-evidence-selected.exe，其 SHA256 与已完整验证的 v13f 二进制完全一致。后续 v13g 提示词实验退步，已撤回。','',
 '## 实现与安全边界','',
 '- 召回检查业务对象、指标定义、筛选、时间、连接、聚合粒度及输出；每个支撑项引用当前真实可用证据。',
 '- 实际 SQL 独立复核意图、筛选、时间、连接、聚合、输出、NULL 与单位；最多两次复核调用，结构修复也计入预算。',
 '- 凭据绑定问题、角色、目录/配置、SQL、选表计划、成本及当前证据；变更后失效。旧评分记录不授权，缺少评测或模型失败不执行。',
 '- 权限、字段、只读 AST、成本限制与一次执行机制继续生效；用户界面不展示 SQL、分数、清单或复核记录。',
 '- 增加不限定状态的“从未发生关联记录”范围校验，防止将取消记录排除后误判为从未发生。','',
 '## 同批真实 HTTP 评测','',
 '使用固定独立期望结果，POST /api/answers 不传来源头、不选库表；原五库 9 题、隔离三库 16 题。结果错误、误澄清与未完成都留在查询分母。初轮与本轮的问题和期望结果一致。','',
 '| 指标 | 原五库初轮 | 原五库选定版 | 原五库后续实验 | 隔离三库初轮 | 隔离三库选定版 | 隔离三库后续实验 |',
 '| --- | --- | --- | --- | --- | --- | --- |',
 ...[['SQL 结果正确','result_correct','queries'],['业务澄清正确','clarification_correct','clarifications'],['无匹配判断正确','no_match_correct','no_match'],['查询来源正确','route_correct','queries']].map(([label,n,d])=>`| ${label} | ${columns.map(k=>`${stats[k][n]}/${stats[k][d]}`).join(' | ')} |`),
 `| 错答 / 查询未完成 / 误澄清 | ${columns.map(k=>`${stats[k].answered_wrong} / ${stats[k].unavailable_queries} / ${stats[k].false_clarifications}`).join(' | ')} |`,'',
 `修复后实际回答 ${main.answered+lab.answered} 条，其中 ${main.answered_at_score_95_or_below+lab.answered_at_score_95_or_below} 条诊断分不超过 95，说明执行已不依赖原门槛；${main.bound_review_and_single_execution+lab.bound_review_and_single_execution} 条均有当前通过的 SQL 复核并只执行一次。`,
 `公开字段隐藏：两批均为 ${main.hidden_fields&&lab.hidden_fields?'通过':'存在问题'}；已知正文技术标识泄漏 ${main.technical_answer_leaks+lab.technical_answer_leaks}；向量回退 ${main.vector_fallbacks+lab.vector_fallbacks}。`,
 `原五库端到端 P50/P95 为 ${main.latency_p50_ms}/${main.latency_p95_ms} ms，隔离三库为 ${lab.latency_p50_ms}/${lab.latency_p95_ms} ms。独立复核会增加延迟和模型调用。`,'',
 '## 越权与记忆分开评测','',
 `- 无登录及伪造令牌 HTTP 请求拦截 ${access.blocked}/${access.total}，未返回数据或查询 ID。该小样本只覆盖入口鉴权，表字段、归属、角色变更、SQL 写操作及执行重放由 Go 回归覆盖。`,
 `- 独立 18 条记忆标签：关键词 Top-1 ${memory.lexical.top1}/18、Hit@2 ${memory.lexical.hit_at_2}/18；混合召回 Top-1 ${memory.hybrid.top1}/18、Hit@2 ${memory.hybrid.hit_at_2}/18，向量回退 ${memory.hybrid.vector_fallbacks}。三个目录的数据集、案例和目录哈希逐一一致。`,
 '- 记忆评测调用真实 Qwen Embedding 和 Qdrant，不调用规划/复核模型；命中率不能当作最终答案准确率。','',
 '## 故障记录与限制','',
 '初轮发现 SQL 复核服务失败、模型把“从未有订单”误作“从未有有效订单”、多余状态筛选、大整数歧义追问。中间候选版又暴露工具 Schema 共享 map 导致 ID 枚举误施加到字段和说明的问题，已修复并新增专项回归。受该确定性缺陷影响的中间批次被主动停止，已有逐题记录保留于 *-final 目录，不纳入完整批次指标。',
 '选定的 v13f 完整批次中，Qwen 将 MAX(id) AS id 误判为禁止别名，导致一次无必要修正并耗尽预算；SQL 结果为 14/15，失败保留。后续 v13g 尝试补充整数与别名语义，但整批 SQL 降至 13/15、必要澄清降至 7/8：还出现把 COUNT 输出 LIMIT 误作输入截断、缺罚息规则请求未完成的问题。因此撤回该提示词实验，源码及运行二进制恢复至 v13f 相同内容。没有用单条成功重试替换失败，也没有拼接不同版本的最好结果。',
 '所有完整初轮、修复后和中间失败均保留；不以单条成功重试替换失败。下面列出修复后仍未通过的问题：','',
 ...[...main.failures,...lab.failures].map(f=>`- ${f.id}：${f.status}；${f.answer||'没有可展示答案'}。错误码 ${f.error_code||'无'}；复核意见：${(f.review_issues||[]).join('；')||'无'}。`),
 ...(lab.failures.some(f=>f.id==='procurement_unused_suppliers'&&(f.review_issues||[]).some(x=>x.includes('LIMIT')))?['- 上述供应商计数的复核意见是模型误判：无 GROUP BY 的 COUNT 先聚合成一行，LIMIT 200 限制返回行数，不截断聚合输入。本轮该请求在修正过程中耗尽预算，未执行业务 SQL；仍按未完成计入 SQL 准确率分母，不能视为查询结果正确。']:[]),
 ...(!main.failures.length&&!lab.failures.length?['- 本次固定样例未发现未通过项。']:[]),'',
 '模型给出的支撑或复核结论仍可能共同误判；这些是固定合成样本上的结果，不能视为生产准确率、数学证明或对旧阈值的严格因果实验。','',
 '## 验证与复现','',
 '- go test ./...、go vet ./... 通过；前端 JavaScript 语法检查通过。专项覆盖低分完整证据、满分缺依据、补检、SQL 修正重检、无效引用、契约修复预算、凭据篡改、旧记录与执行重放。',
 `- LangSmith 云端确认 ${monitoring.cloud_root_name} 及 ${monitoring.sql_review_spans.length} 个 SQL 复核阶段，元数据字段检查 ${monitoring.metadata_only_fields?'通过':'未通过'}。不上传原始 SQL、Prompt、结果或凭据。`,
 '- 主库：node scripts/evidence-rules-main-eval.cjs data/evaluations/NEW_MAIN_DIR',
 '- 隔离三库：node scripts/extended-online-eval.cjs data/evaluations/NEW_LAB_DIR',
 '- 选定版本的完整逐题结果：../evidence-rules-20261127-main-verified/online-report.json 与 ../evidence-rules-20261127-lab-verified/online-report.json；撤回实验保留于 *-release 目录；分项机器可读汇总：summary.json。',''
];
fs.writeFileSync(path.join(root,'REPORT.md'),lines.join('\n'));console.log(JSON.stringify({reports:stats,memory,access:{blocked:access.blocked,total:access.total},monitoring:{sql_review_spans:monitoring.sql_review_spans.length,metadata_only:monitoring.metadata_only_fields}}));
