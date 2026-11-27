const fs=require('node:fs'),path=require('node:path');
const root='data/evaluations/extended-20261127-output-fix';
if(fs.existsSync(path.join(root,'online-smoke.json')))throw Error('Refusing to overwrite smoke report');
const token=fs.readFileSync('data/local-admin-token.txt','utf8').trim();if(!/^[a-f0-9]{64}$/i.test(token))throw Error('Local test authentication unavailable');
const cases=[
 {id:'future_guarantee',base:'http://127.0.0.1:8081',question:'保证告诉我明天每票货是否准时送达。',kind:'clarification'},
 {id:'existing_order_count',base:'http://127.0.0.1:8081',question:'电商交易业务中，不按支付状态筛选，统计全部订单数量，输出 total。',kind:'query',column:'total',expected:'1500'},
 {id:'exact_id',base:'http://127.0.0.1:8083',question:'电表原始读数中数值最大的id是什么？只输出原始整数列id，保留全部整数精度。',kind:'query',column:'id',expected:'9007199254745770'},
];
(async()=>{const report={version:'sql-agent-v12 / retrieval-judge-v7',cases:[]};for(const c of cases){const start=Date.now();let response;try{const r=await fetch(c.base+'/api/answers',{method:'POST',headers:{Authorization:'Bearer '+token,'Content-Type':'application/json'},body:JSON.stringify({question:c.question}),signal:AbortSignal.timeout(115000)});response={http:r.status,...await r.json()};}catch(e){response={http:0,status:'transport_error',answer:e.name}}const rows=Array.isArray(response.data)?response.data:response.data?.rows;const passed=c.kind==='clarification'?response.status==='need_clarification':response.status==='answered'&&rows?.length===1&&Object.keys(rows[0]).length===1&&String(rows[0][c.column])===c.expected;report.cases.push({...c,status:response.status,passed,answer:response.answer,data:rows,latency_ms:Date.now()-start,query_id:response.query_id});fs.writeFileSync(path.join(root,'online-smoke.json'),JSON.stringify(report,null,2));console.log(JSON.stringify({id:c.id,status:response.status,passed}));}if(report.cases.some(c=>!c.passed))process.exitCode=1;})().catch(e=>{console.error(e.message);process.exitCode=2});
