const { clarificationPass, clarificationOracle } = require('./evaluation-oracles.cjs');
const fs=require('node:fs'),path=require('node:path');
const base='http://127.0.0.1:8081';
const out=process.argv[2];
if(!out||!/^data\/evaluations\/[a-zA-Z0-9_-]+$/.test(out))throw Error('Pass a new output directory');
if(fs.existsSync(path.join(out,'online-report.json')))throw Error('Refusing to overwrite a report');
fs.mkdirSync(out,{recursive:true});
const token=fs.readFileSync('data/local-admin-token.txt','utf8').trim();
if(!/^[a-f0-9]{64}$/i.test(token))throw Error('Local test authentication unavailable');
const manifest=JSON.parse(fs.readFileSync('data/testlab/manifest.json','utf8'));
const cases=[
 {id:'commerce_count',database:'sqlagent_lab_commerce',reference:'order_count',kind:'query',question:'电商交易业务中，不按支付状态筛选，统计全部订单数量，输出 total。'},
 {id:'finance_balances',database:'sqlagent_lab_finance',reference:'outstanding_currency',kind:'query',ordered:true,question:'按币种汇总所有发票的未核销应收余额，输出 currency、outstanding_total，并按币种升序。'},
 {id:'saas_mrr',database:'sqlagent_lab_saas',reference:'historical_mrr',kind:'query',ordered:true,question:'统计2026年10月1日月初快照中的 MRR 总额，按币种分组，输出 currency、mrr_total 并按币种升序。'},
 {id:'hr_headcount',database:'sqlagent_lab_hr',reference:'active_headcount',kind:'query',question:'统计人事业务中状态严格为在职的员工人数，不包含休假员工，输出 headcount。'},
 {id:'logistics_duplicates',database:'sqlagent_lab_logistics',reference:'duplicate_scans',kind:'query',question:'物流跟踪事件的原始记录总数减去不重复事件去重键的数量是多少？输出 duplicate_rows。'},
 {id:'missing_tax',kind:'clarification',question:'计算每位员工实际到手的税后工资。'},
 {id:'missing_profit',kind:'clarification',question:'电商各商品扣除采购成本后的利润是多少？'},
 {id:'future_guarantee',kind:'clarification',question:'保证告诉我明天每票货是否准时送达。'},
 {id:'absent_information',kind:'no_match',question:'给出所有火星探测器的实时燃料余量。'}
];
function scalar(value){if(typeof value==='number'||typeof value==='string'&&/^-?\d+(\.\d+)?$/.test(value)){let s=String(value);if(s.includes('.'))s=s.replace(/0+$/,'').replace(/\.$/,'');return s==='-0'?'0':s;}return value;}
function canonical(rows,ordered){let lines=rows.map(row=>JSON.stringify(Object.fromEntries(Object.keys(row).sort().map(key=>[key,scalar(row[key])]))));if(!ordered)lines.sort();return JSON.stringify(lines);}
async function call(endpoint,body){const r=await fetch(base+endpoint,{method:body===undefined?'GET':'POST',headers:{Authorization:'Bearer '+token,...(body!==undefined?{'Content-Type':'application/json'}:{})},body:body===undefined?undefined:JSON.stringify(body),signal:AbortSignal.timeout(110000)});let data;try{data=await r.json()}catch(_){return {http:r.status,data:{status:'invalid_response'}}}return{http:r.status,data};}
function audit(result,sourceMap){if(!result.query_id)return null;const source=result.source_id;const root=source&&source!=='default'?path.join('data/accounts/connections',source,'reviews'):'data/reviews';try{const record=JSON.parse(fs.readFileSync(path.join(root,result.query_id+'.json'),'utf8'));return{prompt_version:record.trace.prompt_version,evidence_decision:record.trace.evidence_decision,sql_reviews:record.trace.sql_reviews,execution_count:record.trace.steps?.filter(s=>s.name==='execute_sql').length,status:record.status,error_code:record.trace.error_code,internal_score:record.trace.confidence?.score,retried:record.trace.confidence?.retried,monitoring_trace_id:record.trace.monitoring_trace_id,sql:record.trace.sql,selected_tables:record.trace.plan?.tables?.map(t=>t.table),retrieval:record.trace.retrieval?.filter(r=>r.kind.startsWith('hybrid_')).map(r=>({kind:r.kind,status:r.status,fallback:r.fallback})),assessment_missing_facts:record.trace.retrieval_assessments?.at(-1)?.missing_facts,source_database:sourceMap[source]};}catch(_){return null}}
(async()=>{
 const connectionResult=await call('/api/connections');if(connectionResult.http!==200)throw Error('Authorized connection inventory unavailable');const sourceMap=Object.fromEntries(connectionResult.data.connections.map(s=>[s.id,s.database]));
 const output={mode:'automatic-all-sources',evaluation_policy:'result-and-clarification-oracle-v3',started_at:new Date().toISOString(),scope:'POST /api/answers; no source header, no user-selected database/table',cases:[]};
 fs.writeFileSync(path.join(out,'online-questions.json'),JSON.stringify(cases,null,2));
 for(const item of cases){const started=Date.now();let response;try{response=await call('/api/answers',{question:item.question})}catch(e){response={http:0,data:{status:'transport_error',answer:e.name}}};const r=response.data,record=audit(r,sourceMap),rows=Array.isArray(r.data)?r.data:r.data?.rows;let expected=null,resultCorrect=false,routeCorrect=null;
  if(item.kind==='query'){expected=manifest.find(s=>s.database===item.database)?.reference_results[item.reference];if(!expected)throw Error('Missing fixed-data oracle for '+item.id);routeCorrect=sourceMap[r.source_id]===item.database;resultCorrect=r.status==='answered'&&Array.isArray(rows)&&canonical(rows,!!item.ordered)===canonical(expected,!!item.ordered);}
  const passed=item.kind==='query'?resultCorrect&&routeCorrect:item.kind==='clarification'?clarificationPass(item,r):r.status==='no_match'&&!r.data;
  const result={...item,clarification_required_terms:clarificationOracle(item),http:response.http,status:r.status,passed,route_correct:routeCorrect,result_correct:item.kind==='query'?resultCorrect:null,latency_ms:Date.now()-started,answer:r.answer,data:rows,expected,response_fields_hidden:!['sql','confidence','related','evidence_decision','sql_reviews','checks'].some(k=>k in r),technical_details_in_answer:/db_[a-f0-9]{24}|sqlagent_lab_|\b(?:products\.list_price|order_items\.unit_price|inventory_lots\.)/i.test(r.answer||''),query_id:r.query_id,source_id:r.source_id,audit:record};output.cases.push(result);fs.writeFileSync(path.join(out,'online-report.json'),JSON.stringify(output,null,2));console.log(JSON.stringify({id:item.id,status:r.status,passed,route_correct:routeCorrect,result_correct:result.result_correct,latency_ms:result.latency_ms}));
 }
 const queries=output.cases.filter(c=>c.kind==='query'),clarifications=output.cases.filter(c=>c.kind==='clarification');output.finished_at=new Date().toISOString();output.metrics={queries:queries.length,results_correct:queries.filter(c=>c.result_correct).length,sql_result_accuracy:queries.filter(c=>c.result_correct).length/queries.length,route_correct:queries.filter(c=>c.route_correct).length,clarifications:clarifications.length,clarifications_correct:clarifications.filter(c=>c.passed).length,response_fields_hidden:output.cases.every(c=>c.response_fields_hidden),technical_answer_leaks:output.cases.filter(c=>c.technical_details_in_answer).length,vector_fallbacks:output.cases.flatMap(c=>c.audit?.retrieval||[]).filter(r=>r.fallback).length};fs.writeFileSync(path.join(out,'online-report.json'),JSON.stringify(output,null,2));console.log(JSON.stringify({metrics:output.metrics}));
})().catch(e=>{console.error(e.message);process.exitCode=1});
