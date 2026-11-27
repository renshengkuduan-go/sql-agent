const { clarificationPass, clarificationOracle } = require('./evaluation-oracles.cjs');
const fs = require('node:fs'), path = require('node:path');
const out = process.argv[2];
if (!out || !/^data\/evaluations\/[a-zA-Z0-9_-]+$/.test(out)) throw Error('Pass a new evaluation output directory.');
if (fs.existsSync(path.join(out, 'online-report.json'))) throw Error('Refusing to replace an existing online report.');
fs.mkdirSync(out, {recursive: true});
const token = fs.readFileSync('data/local-admin-token.txt','utf8').trim();
if (!/^[a-f0-9]{64}$/i.test(token)) throw Error('Local test authentication unavailable');
const manifest = JSON.parse(fs.readFileSync('data/testlab-v2/manifest.json','utf8'));
const definitions = [
  ['procurement','purchase_count'],['procurement','received_currency'],['procurement','unused_suppliers'],
  ['lending','active_loans'],['lending','outstanding_principal'],['lending','due_boundary'],
  ['telemetry','duplicate_deliveries'],['telemetry','valid_logical_readings'],['telemetry','unknown_normalized_values'],['telemetry','bigint_identity'],
  ['procurement','missing_supplier_rating'],['lending','missing_penalty_rule'],['telemetry','missing_tiered_tariff'],['telemetry','missing_carbon_factor'],
];
const cases = definitions.map(([name,id])=>{
 const dataset=JSON.parse(fs.readFileSync(`data/testlab-v2/sqlagent_lab_v2_${name}/cases.json`,'utf8'));
 const item=dataset.find(c=>c.id===id);if(!item)throw Error('Missing case');
 return {id:name+'_'+id,reference:id,database:'sqlagent_lab_v2_'+name,kind:item.expected_status==='need_approval'?'query':'clarification',question:item.question,ordered:!!item.ordered};
});
cases.push({id:'cross_source_ambiguity',kind:'clarification',question:'按币种汇总全部金额给我，没有其他业务限定。'});
cases.push({id:'absent_information',kind:'no_match',question:'查询火星探测器此刻的实时燃料余量。'});
// Normalize only known SQL numeric scalars without passing integers through a
// JavaScript Number. Unsafe integer literals are parsed as strings, preserving
// every digit, so a rounded BIGINT from the API cannot pass by rounded equality.
function parseExact(text){return JSON.parse(text.replace(/(:\s*)(-?\d{16,})(?=\s*[,}\]])/g,'$1"$2"'));}
function scalar(v){if(typeof v==='number'||typeof v==='string'&&/^-?\d+(\.\d+)?$/.test(v)){let s=String(v);if(s.includes('.'))s=s.replace(/0+$/,'').replace(/\.$/,'');return s==='-0'?'0':s;}return v;}
function canonical(rows,ordered){const items=rows.map(r=>JSON.stringify(Object.fromEntries(Object.keys(r).sort().map(k=>[k,scalar(r[k])]))));if(!ordered)items.sort();return JSON.stringify(items);}
async function call(endpoint,body){const r=await fetch('http://127.0.0.1:8083'+endpoint,{method:body===undefined?'GET':'POST',headers:{Authorization:'Bearer '+token,...(body===undefined?{}:{'Content-Type':'application/json'})},body:body===undefined?undefined:JSON.stringify(body),signal:AbortSignal.timeout(115000)});return{http:r.status,data:parseExact(await r.text())};}
function audit(r){if(!r.query_id)return null;const root=r.source_id&&r.source_id!=='default'?path.join('data/testlab-v2/accounts/connections',r.source_id,'reviews'):'data/testlab-v2/reviews';try{const t=parseExact(fs.readFileSync(path.join(root,r.query_id+'.json'),'utf8')).trace;return{prompt_version:t.prompt_version,score:t.confidence?.score,retried:t.confidence?.retried,evidence_decision:t.evidence_decision,sql_reviews:t.sql_reviews,execution_count:t.steps?.filter(s=>s.name==='execute_sql').length,sql:t.sql,error:t.error_code,monitoring_trace_id:t.monitoring_trace_id,missing_facts:t.retrieval_assessments?.at(-1)?.missing_facts,hybrid:t.retrieval?.filter(x=>x.kind.startsWith('hybrid_')).map(x=>({kind:x.kind,status:x.status,fallback:x.fallback})),assessments:t.retrieval_assessments?.map(x=>({decision:x.decision,overall:x.overall_score,coverage:x.coverage_score,status:x.status,checks:x.checks}))};}catch{return null;}}
(async()=>{
 const inventory=await call('/api/connections');if(inventory.http!==200)throw Error('Connection inventory unavailable');
 const databases=Object.fromEntries(inventory.data.connections.map(c=>[c.id,c.database]));
 const result={mode:'automatic-all-sources',evaluation_policy:'result-and-clarification-oracle-v3',started_at:new Date().toISOString(),scope:'isolated MySQL 8.4; 3 authorized sources; no source header; evidence and rules policy, diagnostic scores only',cases:[]};
 fs.writeFileSync(path.join(out,'online-questions.json'),JSON.stringify(cases,null,2));
 const exactManifest=parseExact(fs.readFileSync('data/testlab-v2/manifest.json','utf8'));
 for(const item of cases){const start=Date.now();let response;try{response=await call('/api/answers',{question:item.question})}catch(e){response={http:0,data:{status:'transport_error',answer:e.name}}}const r=response.data;const rows=Array.isArray(r.data)?r.data:r.data?.rows;
  const expected=item.kind==='query'?exactManifest.find(x=>x.database===item.database).reference_results[item.reference]:null;
  const routeCorrect=item.kind==='query'?databases[r.source_id]===item.database:null;
  const correct=item.kind==='query'?r.status==='answered'&&Array.isArray(rows)&&canonical(rows,item.ordered)===canonical(expected,item.ordered):null;
  const passed=item.kind==='query'?correct&&routeCorrect:item.kind==='clarification'?clarificationPass(item,r):r.status==='no_match'&&!r.data;
  const record={...item,clarification_required_terms:clarificationOracle(item),http:response.http,status:r.status,passed,route_correct:routeCorrect,result_correct:correct,answer:r.answer,data:rows,expected,latency_ms:Date.now()-start,query_id:r.query_id,source_id:r.source_id,fields_hidden:!['sql','confidence','related','evidence_decision','sql_reviews','checks'].some(k=>k in r),technical_answer_leak:/db_[a-f0-9]{24}|sqlagent_lab_|[a-z]+_[a-z_]+\.[a-z_]+/i.test(r.answer||''),audit:audit(r)};
  result.cases.push(record);fs.writeFileSync(path.join(out,'online-report.json'),JSON.stringify(result,null,2));console.log(JSON.stringify({id:item.id,status:r.status,passed,route_correct:routeCorrect,result_correct:correct,latency_ms:record.latency_ms}));
 }
 const queries=result.cases.filter(x=>x.kind==='query'),clarifications=result.cases.filter(x=>x.kind==='clarification');
 result.finished_at=new Date().toISOString();result.metrics={queries:queries.length,results_correct:queries.filter(x=>x.result_correct).length,route_correct:queries.filter(x=>x.route_correct).length,clarifications:clarifications.length,clarifications_correct:clarifications.filter(x=>x.passed).length,technical_answer_leaks:result.cases.filter(x=>x.technical_answer_leak).length,fields_hidden:result.cases.every(x=>x.fields_hidden),vector_fallbacks:result.cases.flatMap(x=>x.audit?.hybrid||[]).filter(x=>x.fallback).length};
 fs.writeFileSync(path.join(out,'online-report.json'),JSON.stringify(result,null,2));console.log(JSON.stringify({metrics:result.metrics}));
})().catch(e=>{console.error(e.message);process.exitCode=2});
