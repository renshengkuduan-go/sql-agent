const fs = require('node:fs'), path = require('node:path');
const reportPath = process.argv[2], out = process.argv[3];
if (!reportPath || !out || !/^data\/evaluations\/[a-zA-Z0-9_/-]+\.json$/.test(out)) throw Error('Provide local report and new output JSON path');
if (fs.existsSync(out)) throw Error('Refusing to replace monitoring report');
const env = fs.readFileSync('.env','utf8');
function config(name) {
  const value = env.split(/\r?\n/).find(line => line.startsWith(name+'='))?.slice(name.length+1).trim() || '';
  return value.replace(/^(["'])(.*)\1$/, '$2');
}
const key = config('LANGSMITH_API_KEY');
const endpoint = (config('LANGSMITH_ENDPOINT') || 'https://api.smith.langchain.com').replace(/\/$/, '');
const workspace = config('LANGSMITH_WORKSPACE_ID');
if (!key || !endpoint.startsWith('https://')) throw Error('Cloud monitoring not configured');
const report = JSON.parse(fs.readFileSync(reportPath,'utf8'));
const sample = report.cases.find(c => c.status === 'answered' && c.audit?.monitoring_trace_id);
if (!sample) throw Error('No completed monitored answer available');
const headers = {'x-api-key':key};
if (workspace) headers['x-tenant-id'] = workspace;
async function get(id) {
  const response = await fetch(endpoint+'/runs/'+encodeURIComponent(id), {headers, signal:AbortSignal.timeout(15000)});
  if (response.status !== 200) throw Error('Cloud trace read returned HTTP '+response.status);
  return response.json();
}
(async()=>{
  const root = await get(sample.audit.monitoring_trace_id), children = [];
  const ids = (root.child_run_ids || []).slice(0,128);
  for(let start=0; start<ids.length; start+=6) children.push(...await Promise.all(ids.slice(start,start+6).map(get)));
  const reviews = children.filter(c=>c.name==='sql_agent.sql_rule_review');
  const forbidden = ['prompt','messages','sql','result','password','api_key','evidence','checks'];
  const metadataOnly = [root,...children].every(run=>![...Object.keys(run.inputs||{}),...Object.keys(run.outputs||{})].some(k=>forbidden.includes(k)));
  const output = {sample_case:sample.id,trace_id:root.id,cloud_root_name:root.name,cloud_root_has_error:!!root.error,cloud_child_count:children.length,sql_review_spans:reviews.map(r=>({name:r.name,has_error:!!r.error,decision:r.outputs?.decision,check_count:r.outputs?.check_count,model_called:r.outputs?.model_called})),metadata_only_fields:metadataOnly};
  fs.mkdirSync(path.dirname(out),{recursive:true});
  fs.writeFileSync(out,JSON.stringify(output,null,2));console.log(JSON.stringify(output));
  if(!reviews.length || !metadataOnly || root.error)process.exitCode=1;
})().catch(e=>{console.error(e.message);process.exitCode=2});
