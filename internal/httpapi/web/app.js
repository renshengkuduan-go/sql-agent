'use strict';

const el = id => document.getElementById(id);
const labels = {need_approval:'等待审批', need_clarification:'需要补充', rejected:'已拒绝', executed:'已执行', execution_error:'执行失败', expired:'审批已过期', superseded:'已被替代', executing:'执行中', planning_interrupted:'规划中断', executing_interrupted:'执行已中断'};
const toolLabels = {search_schema:'搜索授权表', describe_schema:'读取表结构', search_knowledge:'检索业务口径', search_examples:'检索正确案例', select_schema:'选择表和字段', check_sql:'校验 SQL', explain_sql:'检查查询成本', request_approval:'提交审批', ask_user:'请求补充', execute_sql:'执行已批准 SQL', inspect_result:'检查结果样本', create_chart:'配置图表', finish_answer:'完成结果解读'};
const editable = ['need_clarification','need_approval','rejected','execution_error'];
let account = null;
let current = null;
let sessionID = '';
let refineID = '';
let busy = false;
let activeView = 'chat';
let catalog = {tables:[]};
let cards = new Map();
let editingUser = null;
let authEpoch = 0;
let toastTimer;
let authSubmitting = false;
let sourceID = 'default';
let connections = [];
let editingConnection = null;
let connectionBusy = false;
let connectionEpoch = 0;
let switchingSource = false;
let inputMode = 'discover';
let lastDiscovery = null;
let answering = false;
let workspaceReady = false;

const queryContext=node('div','composer-context');
const queryContextLabel=node('span');
const rediscoverButton=button('重新找库表','text-button',()=>{
  if(busy || switchingSource)return;
  const question=el('question').value.trim() || lastDiscovery?.question;
  setInputMode('discover');
  if(question){addDiscoveryQuestion(question);el('question').value='';findData(question);}
  else{addMessage('assistant','请描述你要查找的业务信息，我会匹配可访问的数据库和表。');el('question').focus();}
});
queryContext.append(queryContextLabel,rediscoverButton);el('reply-context').before(queryContext);

function canDiscover(){return !!(account?.permissions.discover_data ?? account?.permissions.use_agent);}
function setInputMode(mode){
  inputMode=mode;
  if(mode==='discover')refineID='';
  queryContext.hidden=true;
  queryContextLabel.textContent='自动检索所有可访问数据库';
  el('question').placeholder='描述你想了解的数据，例如：统计订单数量，或查询最近一个月的退款…';
  el('send').setAttribute('aria-label','发送问题');
  el('status').textContent='描述你想了解的数据，我会自动检索所有可访问数据库。';
  controls();
  renderSuggestions();
}

// Add connection controls beside the existing catalog and active-source label.
const connectionsNav=button('▤ 数据库连接','nav-item',()=>setView('connections'));
connectionsNav.id='connections-nav';connectionsNav.dataset.view='connections';connectionsNav.hidden=true;
el('admin-nav').before(connectionsNav);
const sourceSelect=node('select','source-select');sourceSelect.id='source-select';sourceSelect.setAttribute('aria-label','选择数据库连接');
sourceSelect.hidden=true;
el('source-name').hidden=true;el('source-name').after(sourceSelect);
sourceSelect.after(node('span','all-sources-label','全部可访问数据库 · 自动查找'));
el('catalog-view').before(el('connections-view'));
el('permission-notice').querySelector('h2').textContent='添加数据库，开始查询';
el('permission-notice').querySelector('p').textContent='你可以添加自己的数据库，也可以选择有权使用的公共连接。';
el('permission-notice').append(button('添加数据库','primary',()=>setView('connections')));
setInputMode('discover');
el('chat-view').classList.add('inspector-hidden');el('toggle-inspector').hidden=true;
el('welcome').querySelector('h2').textContent='你想了解哪些数据？';
el('welcome').querySelector('p').textContent='直接描述你的业务问题，我会自动查找相关数据并回答。';

function setAuthBusy(value) {
  authSubmitting=value;
  for(const id of ['login-submit','register-submit','login-tab','register-tab'])el(id).disabled=value;
}
function setAuthMode(mode) {
  if(authSubmitting)return;
  const registering=mode==='register';
  el('login-form').hidden=registering;el('register-form').hidden=!registering;
  el('auth-greeting').textContent=registering?'欢迎加入':'欢迎回来';
  el('auth-title').textContent=registering?'创建你的数据账号':'登录你的数据工作区';
  el('auth-copy').textContent=registering?'创建账号后，即可登录查看你的访问权限。':'使用账号登录，开始你的数据探索。';
  el('auth-help').textContent=registering?'注册后即可添加自己的数据库，个人连接仅自己可见。':'登录后添加个人数据库，或使用已授权的公共连接。';
  el('login-error').textContent='';el('register-error').textContent='';el('auth-notice').hidden=true;
  el('password').value='';el('register-password').value='';el('register-confirm').value='';
  el('password').type='password';el('register-password').type='password';
  el('show-password').textContent='显示';el('show-register-password').textContent='显示';
  for(const item of document.querySelectorAll('[data-auth-tab]')){
    const active=item.dataset.authTab===mode;
    item.classList.toggle('active',active);item.setAttribute('aria-selected',String(active));
  }
}

function node(tag, className, text) {
  const item = document.createElement(tag);
  if (className) item.className = className;
  if (text !== undefined) item.textContent = text;
  return item;
}
function button(text, className, action) {
  const item = node('button', className, text);
  item.type = 'button'; item.onclick = action;
  return item;
}
function toast(message) {
  el('toast').textContent = message; el('toast').hidden = false;
  clearTimeout(toastTimer); toastTimer = setTimeout(() => {el('toast').hidden = true;}, 4000);
}
function sessionKey() {return `sql-agent-auto-session:${account?.user.id || ''}`;}
function remember() {
  if (!account) return;
  try {if (sessionID) sessionStorage.setItem(sessionKey(),JSON.stringify({id:sessionID,source:sourceID})); else sessionStorage.removeItem(sessionKey());} catch (_) {}
}
function scrollBottom() {
  const area = el('conversation-scroll'); area.scrollTop = area.scrollHeight;
}
function controls() {
  el('source-select').disabled=busy || connectionBusy || switchingSource;
  el('connections-nav').disabled=busy || switchingSource;
  el('send').disabled = !workspaceReady || busy || switchingSource || !canDiscover();
  el('question').disabled = !workspaceReady || busy || switchingSource || !canDiscover();
  el('new-chat').disabled = !workspaceReady || busy || switchingSource || !canDiscover();
  rediscoverButton.disabled=busy || switchingSource;
  for(const item of document.querySelectorAll('[data-discovery-source]'))item.disabled=busy || switchingSource;
  for(const item of document.querySelectorAll('[data-query-example]'))item.disabled=busy || switchingSource;
  el('reply-context').hidden = !refineID;
  for (const item of document.querySelectorAll('[data-query-action]')) item.disabled = busy || switchingSource || item.dataset.queryId !== current?.query_id || !account?.permissions.use_agent;
}

function showLogin() {
  workspaceReady=false;
  lastDiscovery=null;
  setInputMode('discover');
  connectionEpoch++;sourceID='default';connections=[];editingConnection=null;connectionBusy=false;switchingSource=false;
  sourceSelect.replaceChildren(new Option('系统数据库','default'));el('connection-list').replaceChildren();el('connection-form').reset();
  if(el('connection-dialog').open)el('connection-dialog').close();
  authEpoch++; account = null; current = null; sessionID = ''; refineID = ''; busy = false;
  cards.clear(); catalog = {tables:[]};
  el('app').hidden = true; el('login-screen').hidden = false;
  el('messages').replaceChildren(); el('session-list').replaceChildren(); el('schema-grid').replaceChildren(); el('users-list').replaceChildren(); el('permission-tables').replaceChildren();
  if (el('user-dialog').open) el('user-dialog').close();
  setAuthBusy(false);setAuthMode('login');
}
async function readStream(response, epoch=authEpoch) {
  const reader = response.body.getReader();
  const decoder = new TextDecoder();
  let pending = '', outcome, failure;
  function consume(frame) {
    const data = frame.split('\n').filter(line => line.startsWith('data:')).map(line => line.slice(5).trimStart()).join('\n');
    if (!data) return;
    const event = JSON.parse(data);
    if (event.type === 'progress' && epoch===authEpoch) showProgress(event.data);
    if (event.type === 'result') outcome = event.data;
    if (event.type === 'error') failure = event.data;
  }
  try {
    while (true) {
      const {value,done} = await reader.read();
      pending += decoder.decode(value,{stream:!done});
      pending = pending.replace(/\r\n/g,'\n');
      let boundary;
      while ((boundary=pending.indexOf('\n\n')) !== -1) {consume(pending.slice(0,boundary));pending=pending.slice(boundary+2);}
      if (done) break;
    }
    if (pending.trim()) consume(pending);
  } finally {reader.releaseLock();}
  if (failure) throw new Error(failure.message || failure.error);
  if (!outcome) throw new Error('连接结束但未收到最终状态，请恢复会话核对执行结果。');
  return outcome;
}
async function request(path, body, streaming=false) {
  const epoch=authEpoch;
  const headers = {'Accept':streaming?'text/event-stream':'application/json'};
  if(sourceID!=='default' && (path==='/api/auth/me' || path==='/api/catalog' || path==='/api/answers' || path.startsWith('/api/queries') || path.startsWith('/api/sessions')))headers['X-Data-Source']=sourceID;
  if (body !== undefined) {headers['Content-Type']='application/json';if(account?.csrf_token) headers['X-CSRF-Token']=account.csrf_token;}
  const response = await fetch(path,{method:body===undefined?'GET':'POST',headers,credentials:'same-origin',body:body===undefined?undefined:JSON.stringify(body)});
  if (response.headers.get('Content-Type')?.includes('text/event-stream')) {
    const result=await readStream(response,epoch);
    if(epoch!==authEpoch)throw new Error('登录账号已切换，请重试。');
    return result;
  }
  const data = await response.json();
  if(epoch!==authEpoch)throw new Error('登录账号已切换，请重试。');
  if (!response.ok) {
    if (response.status===401 && !path.endsWith('/login')) showLogin();
    throw new Error(data.message || data.error || '请求失败，请重试。');
  }
  return data;
}

async function applyAccount(data) {
  account=data; el('login-screen').hidden=true; el('app').hidden=false;
  el('display-name').textContent=data.user.display_name;
  el('avatar').textContent=data.user.display_name.slice(0,1).toUpperCase();
  el('role-label').textContent='个人工作区';
  el('connections-nav').hidden=!data.permissions.manage_connections;
  el('source-name').textContent=data.data_source || '业务数据源';
  el('table-count').hidden=true;
  el('admin-nav').hidden=!data.permissions.manage_users;
  el('catalog-nav').disabled=!data.permissions.use_agent;
  el('access-label').textContent=canDiscover()?'自动检索授权数据':'添加数据库以开始查询';
  el('runtime-notice').hidden=data.model_configured;
  el('runtime-notice').textContent='回答服务尚未配置，请先完成模型配置。';
  try {const saved=JSON.parse(sessionStorage.getItem(sessionKey()) || 'null');if(saved){sessionID=saved.id || '';sourceID=saved.source || 'default';}} catch (_) {}
  setView(activeView==='admin' && !data.permissions.manage_users?'chat':activeView);
  controls();
  await loadCatalog();
  await loadSessions();
  if(data.permissions.manage_connections)await loadConnections();
}
async function refreshAccount() {await applyAccount(await request('/api/auth/me'));}

async function loadConnections() {
  const epoch=++connectionEpoch;
  const data=await request('/api/connections');
  if(epoch!==connectionEpoch)return;
  connections=data.connections;
  if(sourceID!=='default' && !connections.some(item=>item.id===sourceID)) {
    sourceID='default';sessionID='';clearQuery();await refreshAccount();return;
  }
  const options=[new Option(`${data.default_name || '系统数据库'} · 系统`, 'default')];
  for(const item of connections)options.push(new Option(`${item.name}${item.scope==='public'?' · 公共':''}`,item.id));
  sourceSelect.replaceChildren(...options);sourceSelect.value=sourceID;
  el('connection-list').replaceChildren();
  const system=node('article','connection-card');
  system.append(node('strong','',data.default_name || '系统数据库'),node('p','muted','系统公共数据库 · 按已有数据授权自动检索'));
  el('connection-list').append(system);
  for(const item of connections) {
    const card=node('article','connection-card');
    card.append(node('strong','',item.name),node('span','small-tag',item.scope==='public'?'公共连接':'个人连接'),node('p','muted',`${item.host}:${item.port} / ${item.database}`),node('p','muted',`${item.table_count} 张表 · ${item.username}`));
    const actions=node('div','connection-actions');
    if(item.can_manage)actions.append(button('编辑 / 更新表结构','text-button',()=>openConnection(item)),button('删除','text-button',()=>removeConnection(item)));
    card.append(actions);el('connection-list').append(card);
  }
}

async function switchSource(id,{preserveDiscovery=false}={}) {
  if(busy || connectionBusy || switchingSource)return false;
  if(sourceID===id)return true;
  const discoveryMessages=preserveDiscovery?[...el('messages').querySelectorAll('[data-discovery-message]')]:[];
  const draft=el('question').value;
  switchingSource=true;
  const previous=sourceID;
  let switched=false;
  remember();sourceID=id;authEpoch++;sessionID='';clearQuery();
  sourceSelect.disabled=true;
  try {await refreshAccount();setInputMode('query');setView('chat');switched=true;}
  catch(error){sourceID=previous;authEpoch++;try{await refreshAccount();}catch(_){}toast(error.message);}
  finally{
    if(discoveryMessages.length){el('messages').append(...discoveryMessages);el('welcome').hidden=true;}
    el('question').value=draft;switchingSource=false;controls();
  }
  return switched;
}

function openConnection(item=null) {
  if(busy || connectionBusy || switchingSource)return;
  editingConnection=item;el('connection-form').reset();el('connection-error').textContent='';
  el('connection-title').textContent=item?'编辑数据库连接':'添加数据库';
  for(const field of ['name','host','port','database','username'])el(`connection-${field}`).value=item?.[field] || (field==='port'?'3306':'');
  el('connection-scope').value=item?.scope || 'personal';
  el('connection-scope').querySelector('[value="public"]').hidden=!account?.permissions.manage_users;
  el('connection-scope').disabled=!account?.permissions.manage_users;
  el('connection-tls').checked=item?.tls==='true';
  el('connection-password').placeholder=item?'留空保留原密码':'数据库密码';
  el('connection-dialog').showModal();
}

function connectionInput() {
  const input={};
  for(const field of ['name','host','port','database','username','scope'])input[field]=el(`connection-${field}`).value.trim();
  input.tls=el('connection-tls').checked?'true':'false';
  const password=el('connection-password').value;
  if(el('connection-clear-password').checked)input.password='';
  else if(password || !editingConnection)input.password=password;
  return input;
}

function setConnectionBusy(value) {
  connectionBusy=value;
  for(const input of el('connection-form').querySelectorAll('input,select,button'))input.disabled=value;
  if(!value)el('connection-scope').disabled=!account?.permissions.manage_users;
  controls();
}

async function submitConnection(test=false) {
  if(connectionBusy || !el('connection-form').reportValidity())return;
  const input=connectionInput();const id=editingConnection?.id;
  el('connection-error').textContent=test?'正在测试连接…':'正在连接并导入表结构…';setConnectionBusy(true);
  try {
    const path=id?`/api/connections/${encodeURIComponent(id)}`:'/api/connections';
    const data=await request(test?`${path}/test`:path,input);
    if(test){el('connection-error').textContent=`连接成功，可查询 ${data.table_count} 张表。`;return;}
    el('connection-dialog').close();el('connection-password').value='';
    if(sourceID===data.connection.id){authEpoch++;sessionID='';clearQuery();}
    await refreshAccount();toast('数据库连接已保存，表结构已导入。');
  }catch(error){el('connection-error').textContent=error.message;}
  finally{setConnectionBusy(false);}
}

async function removeConnection(item) {
  if(busy || connectionBusy || switchingSource || !window.confirm(`删除连接“${item.name}”？数据库中的数据不会被删除。`))return;
  try {
    await request(`/api/connections/${encodeURIComponent(item.id)}/delete`,{});
    if(sourceID===item.id){sourceID='default';authEpoch++;sessionID='';clearQuery();}
    await refreshAccount();toast('数据库连接已删除。');
  }catch(error){toast(error.message);}
}

sourceSelect.onchange=()=>switchSource(sourceSelect.value);
el('create-connection').onclick=()=>openConnection();
el('close-connection').onclick=()=>{if(!connectionBusy)el('connection-dialog').close();};
el('connection-dialog').addEventListener('cancel',event=>{if(connectionBusy)event.preventDefault();});
el('test-connection').onclick=()=>submitConnection(true);
el('connection-form').onsubmit=event=>{event.preventDefault();submitConnection(false);};

function setView(view) {
  if (view==='admin' && !account?.permissions.manage_users) return;
  activeView=view;
  el('app').classList.remove('sidebar-open');
  for (const item of document.querySelectorAll('[data-view]')) item.classList.toggle('active',item.dataset.view===view);
  el('chat-view').hidden=view!=='chat' || !canDiscover();
  el('permission-notice').hidden=view!=='chat' || canDiscover();
  el('catalog-view').hidden=view!=='catalog'; el('admin-view').hidden=view!=='admin';el('connections-view').hidden=view!=='connections';
  const titles={chat:['智能查询','连接业务问题与数据答案'],catalog:['数据目录','探索当前连接的数据结构'],connections:['数据库连接','管理个人数据库与公共连接'],admin:['账号与权限','管理成员与公共数据访问范围']};
  el('page-title').textContent=titles[view][0]; el('page-description').textContent=titles[view][1];
  if (view==='catalog') renderCatalog();
  if (view==='admin') loadAdmin().catch(error => {el('admin-status').textContent=error.message;});
  if (view==='connections') loadConnections().catch(error=>toast(error.message));
}
function clearQuery() {
  current=null; refineID=''; cards=new Map();
  el('messages').replaceChildren();el('welcome').hidden=false;
  el('events').replaceChildren(node('li','timeline-empty','等待新的数据问题'));
  el('query-summary').replaceChildren(node('p','muted','发起问题后，在这里查看查询状态与执行依据。'));
  el('evidence-section').hidden=true;el('question').value='';
  setInputMode(inputMode);
}
function addMessage(role,text) {
  el('welcome').hidden=true;
  const article=node('article',`message ${role}`);
  if (role==='user') article.append(node('div','message-body',text));
  else {const heading=node('div','assistant-heading');heading.append(node('span','assistant-avatar','S'),node('span','','SQL Agent'));article.append(heading,node('div','assistant-body',text));}
  el('messages').append(article);return article;
}
function showProgress(event) {
  if(answering){
    const names={request:'正在接收问题…',result_memory:'正在检索历史结果…',source_routing:'正在检索可访问的数据…',context:'正在查找相关信息…',retrieval_evaluation:'正在查找相关信息…',confidence_retrieval:'正在查找相关信息…',planning:'正在整理回答…',answer_validation:'正在核对回答…',execution:'正在查询数据…',analysis:'正在整理答案…'};
    if(names[event.stage])el('status').textContent=names[event.stage];return;
  }
  const names={request:'接收问题',context:'加载授权上下文',retrieval_evaluation:'检查检索依据',planning:'规划下一步',execution:'执行查询',analysis:'分析结果'};
  const name=toolLabels[event.tool] || names[event.stage] || event.stage;
  const list=el('events');
  if (list.querySelector('.timeline-empty')) list.replaceChildren();
  let item=list.lastElementChild;
  if (!item || item.dataset.name!==name || !item.classList.contains('started') || event.status==='started') {
    item=node('li');item.dataset.name=name;list.append(item);
  }
  item.className=event.status;
  item.replaceChildren(node('span','',name),node('small','',`${{started:'进行中',ok:'已完成',error:'未通过，继续调整'}[event.status] || event.status}${event.duration_ms?` · ${event.duration_ms} ms`:''}`));
  while (list.children.length>60) list.firstChild.remove();
  el('status').textContent=`${name}${event.status==='started'?'…':event.status==='error'?'未通过，正在调整。':'已完成。'}`;
}
function queryAction(text,className,data,action) {
  const item=button(text,className,() => run(action));
  item.dataset.queryAction='true';item.dataset.queryId=data.query_id;return item;
}
function sqlBlock(sql) {
  const block=node('div','sql-block');const toolbar=node('div','sql-toolbar');
  toolbar.append(node('span','','SQL · MySQL'),button('复制 SQL','text-button',async()=>{try {await navigator.clipboard.writeText(sql);toast('SQL 已复制。');}catch(_){toast('复制失败，请选中 SQL 复制。');}}));
  const pre=node('pre');pre.append(node('code','',sql));block.append(toolbar,pre);return block;
}
function queryStatus(data){return data.status==='rejected' && ['loop_budget_exceeded','loop_timeout','retrieval_judge_unavailable','planning_model_error','repeated_action'].includes(data.error_code)?'暂未完成':labels[data.status] || data.status;}
function queryFailureMessage(data){
  const messages={loop_budget_exceeded:'本次规划达到处理预算，尚未执行 SQL。可先找库找表、缩小查询范围，或新建会话后重试。',loop_timeout:'本次规划等待超时，尚未执行 SQL。可先确认相关数据表，再使用明确的时间范围和统计指标重试。',retrieval_judge_unavailable:'检索评测暂时未完成，尚未执行 SQL。你仍可先查看相关库表，稍后再查询数据。',planning_model_error:'查询规划服务暂时不可用，尚未执行 SQL。可先查找相关数据库和表，稍后重试。',repeated_action:'规划未取得进一步进展，已停止本次尝试。可先选择相关数据库和表，再补充查询条件。',no_authorized_schema:'当前连接没有可查询的授权表。可选择有权使用的数据库，或联系管理员。'};
  return messages[data.error_code] || '本次查询未完成。请确认数据库、表名和查询条件后重试；也可以先查找相关库表。';
}
async function findData(question){
  if(busy || switchingSource || !canDiscover())return;
  const epoch=authEpoch;let resultArticle=null;busy=true;refineID='';controls();el('status').textContent='正在匹配可访问的数据库和数据表…';
  try{const result=await request('/api/discovery',{question});if(epoch===authEpoch)resultArticle=renderDiscovery(result);}
  catch(error){if(epoch===authEpoch){addMessage('assistant',error.message);el('status').textContent=error.message;}}
  finally{if(epoch===authEpoch){busy=false;controls();if(resultArticle?.isConnected)resultArticle.scrollIntoView({block:'start',behavior:'smooth'});else scrollBottom();}}
}
function addDiscoveryQuestion(question){const article=addMessage('user',question);article.dataset.discoveryMessage='question';return article;}
function isDirectoryQuestion(question){
  if(/统计|总数|数量|金额|行数|记录|\b(?:count|sum|avg)\b/i.test(question))return false;
  return /^(?:show|list)\s+(?:(?:all|the|my)\s+)?(?:tables?|databases?|schemas?)\b/i.test(question.trim()) || /^(?:desc|describe)\s+[a-z_]/i.test(question.trim()) || /(?:哪些|有什么|列出|查看|看看|查询|所有|全部).*(?:数据库|数据表|库表|表结构|表名|字段|表)(?:的)?(?:名称|名字|列表|结构|信息)?[？?。.!！\s]*$/.test(question);
}
async function submitDataQuestion(question,{fresh=false,refresh=false}={}){
  if(busy || switchingSource || connectionBusy || !question?.trim())return;
  if(fresh){current=null;refineID='';sessionID='';remember();}
  const requestQuestion=current?.status==='need_clarification' && current.question?current.question+'\n补充业务条件：'+question:question;
  const latestUser=[...el('messages').querySelectorAll('.message.user .message-body')].at(-1);
  if(latestUser?.textContent!==question)addMessage('user',question);
  el('question').value='';scrollBottom();
  answering=true;
  try{await run(()=>request('/api/answers',{question:requestQuestion,session_id:sessionID,refresh},true));}finally{answering=false;}
}
function renderDiscovery(result){
  current=null;refineID='';lastDiscovery=result;
  const article=addMessage('assistant','');article.dataset.discoveryMessage='result';const body=article.querySelector('.assistant-body');body.replaceChildren();body.classList.add('discovery-result');
  body.append(node('h3','',result.status==='matched'?'相关数据库和数据表':result.status==='no_sources'?'添加数据源后开始查找':result.status==='incomplete'?'目录暂未完整读取':'未找到匹配的库表'),node('p','discovery-summary',result.message));
  for(const warning of result.warnings || [])body.append(node('p','result-warnings',warning));
  const sources=result.sources?.length?result.sources:result.suggestions || [];
  if(!result.sources?.length && sources.length)body.append(node('p','discovery-reference','可用目录参考 · 以下内容未命中当前描述'));
  for(const source of sources){
    const card=node('section','discovery-source');const head=node('div','discovery-source-heading');
    head.append(node('strong','',source.name),node('span','small-tag',`${source.table_count} 张表或视图`));card.append(head);
    if(source.database)card.append(node('code','discovery-database',source.database));
    const list=node('ul','discovery-tables');
    for(const table of source.tables || []){
      const item=node('li');const title=node('div','discovery-table-title');title.append(node('code','',table.name),node('span','muted',`${table.column_count} 个字段`));item.append(title);
      if(table.description)item.append(node('p','',table.description));
      if(table.matched_columns?.length)item.append(node('p','discovery-fields','匹配字段：'+table.matched_columns.map(c=>c.name).join('、')));
      item.append(node('span','discovery-reason',table.reason));list.append(item);
    }
    card.append(list);
    if(source.truncated)card.append(node('p','muted','当前展示部分目录。'));
    body.append(card);
  }
  if(result.truncated)body.append(node('p','muted','匹配的数据库连接较多，当前展示排名靠前的 20 个；可补充关键词缩小范围。'));
  if(result.status==='no_sources')body.append(button('添加数据库','primary',()=>setView('connections')));
  el('query-summary').replaceChildren(node('p','',`${result.available_sources} 个可访问连接 · ${result.matched_tables} 张匹配表`));
  el('events').replaceChildren(node('li','ok','读取授权目录并匹配表、字段'));el('evidence-section').hidden=true;
  el('status').textContent=result.status==='matched'?'目录已展示。你可以直接提问查询业务数据。':result.status==='no_match'?'未找到匹配信息，可补充业务描述。':result.message;controls();
  return article;
}
function renderAnswer(data){
  if(data.source_id)sourceID=data.source_id;
  if(data.session_id){sessionID=data.session_id;remember();}
  let article;
  if(data.related){
    article=renderDiscovery(data.related);
  }else{
    article=data.query_id && !data.memory?.hit?cards.get(data.query_id):null;
    if(!article)article=addMessage('assistant','');
    article.replaceChildren();
    const heading=node('div','assistant-heading');heading.append(node('span','assistant-avatar','S'),node('span','','SQL Agent'));
    const body=node('div','answer-body');body.append(node('p','answer-text',data.answer || '请补充你想了解的数据。'));
    if(data.data!==undefined)body.append(resultView({...data,answer:''}));
    else if(data.question && data.status!=='need_clarification')body.append(button('重新回答','secondary',()=>submitDataQuestion(data.question,{fresh:true})));
	if(data.memory?.hit)body.append(node('p','muted',`来自已保存的结果 · 查询时间 ${new Date(data.memory.saved_at).toLocaleString()} · 10 分钟内有效`));
	if(data.memory_unavailable)body.append(node('p','muted','本次查询已完成，结果记忆暂未保存。'));
	if(data.status==='answered' && data.data!==undefined)body.append(button('重新查询','secondary',()=>submitDataQuestion(data.question,{refresh:true})));
    article.append(heading,body);
  }
  if(data.query_id)cards.set(data.query_id,article);
  current=data;refineID='';setInputMode('query');
  el('reply-context').hidden=true;el('chat-view').classList.add('inspector-hidden');el('toggle-inspector').hidden=true;
  el('status').textContent=data.status==='answered'?'回答已完成。':data.status==='need_clarification'?'请补充业务条件，我会继续查找相关数据。':data.answer || '请描述你想了解的数据。';controls();scrollBottom();
}
function renderQuery(data){
  if(data.confidence_route){renderAnswer(data);return;}
  renderAnswer({query_id:data.query_id,session_id:data.session_id,question:data.question,status:'legacy',answer:'这是旧版查询记录。请重新提问获取最新答案。'});
}
function renderInspector(data) {
  const summary=el('query-summary');summary.replaceChildren(node('span',`state-tag ${data.status}`,queryStatus(data)));
  const rows=[['选用数据表',String(data.plan?.length || 0)],['估算扫描行数',data.cost?data.cost.estimated_rows.toLocaleString():'—'],['工具调用',String(data.actions?.length || 0)]];
  for (const [key,value] of rows) {const row=node('div','summary-row');row.append(node('span','',key),node('strong','',value));summary.append(row);}
  if (data.actions?.length) {
    el('events').replaceChildren();
    for (const action of data.actions) showProgress({stage:action.phase || 'tool',tool:action.tool,status:action.status,duration_ms:action.duration_ms});
  }
  el('evidence').replaceChildren();
  for (const id of data.knowledge_ids || []) el('evidence').append(node('code','',id));
  if (data.example_count) el('evidence').append(node('span','',`参考正确案例 ${data.example_count} 条`));
  el('evidence-section').hidden=!el('evidence').children.length;
}
function resultView(data) {
  const area=node('section','result-area');const rows=Array.isArray(data.data)?data.data:data.data.rows || [];
  const columns=[...new Set(rows.flatMap(Object.keys))];
  const tabs=node('div','result-tabs');const tablePane=node('div');const chartPane=node('div');chartPane.hidden=true;
  const tableTab=button('数据表','result-tab active',()=>{tablePane.hidden=false;chartPane.hidden=true;tableTab.classList.add('active');chartTab?.classList.remove('active');});
  tabs.append(tableTab);let chartTab;
  if (data.analysis?.chart) {
    chartTab=button('可视化','result-tab',()=>{tablePane.hidden=true;chartPane.hidden=false;tableTab.classList.remove('active');chartTab.classList.add('active');drawChart(canvas,data.analysis.chart,rows);});tabs.append(chartTab);
  }
  tabs.append(button('导出 CSV','text-button',()=>exportCSV(rows,columns)));
  const tableScroll=node('div','table-scroll');const table=node('table');tableScroll.append(table);
  const footer=node('div','pagination');let page=0;const pageSize=15;
  function drawTable() {
    table.replaceChildren();const head=node('thead');const header=node('tr');
    for (const column of columns) header.append(node('th','',column));head.append(header);table.append(head);
    const body=node('tbody');
    for (const row of rows.slice(page*pageSize,(page+1)*pageSize)) {
      const tr=node('tr');
      for (const column of columns) {const value=row[column];tr.append(node('td',value===null?'null':'',value===null?'NULL':typeof value==='object'?JSON.stringify(value):String(value ?? '')));}
      body.append(tr);
    }
    table.append(body);footer.replaceChildren(node('span','',`共 ${rows.length} 行 · ${columns.length} 列`));
    if (rows.length>pageSize) {
      const previous=button('上一页','',()=>{page--;drawTable();});previous.disabled=page===0;
      const next=button('下一页','',()=>{page++;drawTable();});next.disabled=(page+1)*pageSize>=rows.length;
      footer.append(previous,node('span','',`${page+1} / ${Math.ceil(rows.length/pageSize)}`),next);
    }
  }
  drawTable();tablePane.append(tableScroll,footer);
  if (!rows.length) tablePane.append(node('p','query-note','当前筛选条件下没有返回记录。可检查时间范围、状态和关键词；这不代表整张数据表为空。'));
  const canvas=node('canvas','result-chart');canvas.setAttribute('role','img');chartPane.append(canvas,node('p','chart-caption','图表按查询返回顺序展示前 40 行，未另行聚合。'));
  area.append(tabs,tablePane,chartPane);
  if (data.answer) area.append(node('p','result-answer',data.answer));
  const warnings=[...(data.analysis?.warnings || [])];if(data.summary_unavailable) warnings.push('模型解读未完成，以上为已成功查询的数据。');
  if (warnings.length) area.append(node('p','result-warnings',warnings.join('\n')));
  const feedback=node('div','query-actions');const feedbackNote=node('p','feedback-note');
  for (const [text,correct] of [['结果正确，保存案例',true],['撤回案例',false]]) {
    feedback.append(button(text,correct?'secondary':'text-button',async()=>{
      if (busy) return;
      try {await request(`/api/queries/${data.query_id}/feedback`,{correct});feedbackNote.textContent=correct?'已保存为你的正确案例，后续问题可检索参考。':'已从正确案例库移除。';}catch(error){toast(error.message);}
    }));
  }
  area.append(feedback,feedbackNote);return area;
}
function exportCSV(rows,columns) {
  function cell(value) {
    let text=value===null || value===undefined?'':typeof value==='object'?JSON.stringify(value):String(value);
    if (typeof value==='string' && /^[=+\-@\t\r]/.test(text)) text="'"+text;
    return '"'+text.replaceAll('"','""')+'"';
  }
  const csv='\uFEFF'+[columns.map(cell).join(','),...rows.map(row=>columns.map(column=>cell(row[column])).join(','))].join('\r\n');
  const url=URL.createObjectURL(new Blob([csv],{type:'text/csv;charset=utf-8'}));const link=node('a');link.href=url;link.download='sql-query-results.csv';link.click();setTimeout(()=>URL.revokeObjectURL(url),1000);
}
function drawChart(canvas,spec,rows) {
  const points=rows.slice(0,40).filter(row=>row[spec.y]!==null && Number.isFinite(Number(row[spec.y])));
  if (!points.length) return;
  const width=Math.max(250,canvas.parentElement.clientWidth),height=240,ratio=window.devicePixelRatio || 1;
  canvas.width=width*ratio;canvas.height=height*ratio;
  canvas.setAttribute('aria-label',`${spec.x} 与 ${spec.y} 的${spec.type==='line'?'折线图':'柱状图'}`);
  const ctx=canvas.getContext('2d');ctx.scale(ratio,ratio);ctx.font='12px system-ui';
  const left=65,right=width-12,top=22,bottom=height-45,values=points.map(row=>Number(row[spec.y]));
  const min=Math.min(0,...values),max=Math.max(0,...values),range=max-min || 1;
  const y=value=>bottom-(value-min)/range*(bottom-top);const step=(right-left)/points.length;const x=index=>left+step*(index+.5);
  ctx.strokeStyle='#eee7f5';ctx.fillStyle='#626874';
  for(let tick=0;tick<=4;tick++){const value=min+range*tick/4,pos=y(value);ctx.beginPath();ctx.moveTo(left,pos);ctx.lineTo(right,pos);ctx.stroke();ctx.textAlign='right';ctx.fillText(Number(value.toPrecision(4)).toLocaleString(),left-9,pos+3);}
  ctx.fillStyle='#a68ad7';ctx.strokeStyle='#9675cb';ctx.lineWidth=2;
  if(spec.type==='line'){ctx.beginPath();values.forEach((value,i)=>i?ctx.lineTo(x(i),y(value)):ctx.moveTo(x(i),y(value)));ctx.stroke();}
  else {const barWidth=Math.max(2,step*.55);values.forEach((value,i)=>ctx.fillRect(x(i)-barWidth/2,Math.min(y(value),y(0)),barWidth,Math.max(1,Math.abs(y(value)-y(0)))));}
  ctx.textAlign='center';ctx.fillStyle='#626874';const labelStep=Math.max(1,Math.ceil(points.length/7));
  points.forEach((row,i)=>{if(i%labelStep===0)ctx.fillText(String(row[spec.x] ?? 'NULL').slice(0,10),x(i),bottom+22);});
}

async function run(action) {
  if(busy) return;busy=true;controls();const epoch=authEpoch;
  el('events').replaceChildren();el('status').textContent='正在处理…';
  try {const data=await action();if(epoch!==authEpoch)return;if(data?.query_id || data?.confidence_route)renderQuery(data);await loadSessions();}
  catch(error){if(epoch===authEpoch) {el('status').textContent=error.message;addMessage('assistant',error.message);toast(error.message);if(current?.query_id){try {renderQuery(await request(`/api/queries/${current.query_id}`));}catch(_){}}}}
  finally {if(epoch===authEpoch){busy=false;controls();scrollBottom();}}
}
async function loadSessions() {
  el('session-list').replaceChildren();
  if(!canDiscover()) return;
  try {
    const data=await request('/api/answer-sessions');
    for(const session of data.sessions || []) {
      const item=button('',`session-item${session.session_id===sessionID?' active':''}`,()=>{if(!busy)restoreSession(session.session_id,session.source_id).catch(error=>toast(error.message));});
      item.append(node('span','session-icon','◌'),node('span','',session.title));el('session-list').append(item);
    }
  } catch(_) { /* The workspace remains usable while the query backend is not configured. */ }
  if(!el('session-list').children.length) el('session-list').append(node('p','list-empty','暂无会话，开始一次数据探索吧。'));
}
async function restoreSession(id,source=sourceID) {
  sourceID=source || 'default';
  const session=await request(`/api/sessions/${id}`);
  clearQuery();setInputMode('query');sessionID=id;remember();setView('chat');
  const messages=session.messages || [];
  for(let i=0;i<messages.length;i++) {
    const message=messages[i];
    if(message.role==='user')addMessage('user',message.content);
    else if(i!==messages.length-1 || !session.last_query_id) {
      let text=message.content;
      try{const snapshot=JSON.parse(text);text=snapshot.clarification || (snapshot.confidence_route?'可查看最近回答或重新提问。':labels[snapshot.planning_status] || '历史查询记录');}catch(_){}
      addMessage('assistant',text);
    }
  }
  if(session.last_query_id)renderQuery({...await request(`/api/queries/${session.last_query_id}`),session_id:id});
  await loadSessions();scrollBottom();
}
async function loadCatalog() {
  catalog={tables:[]};
  if(account?.permissions.use_agent) {try {catalog=await request('/api/catalog');}catch(_) {}}
  renderSuggestions();renderCatalog();
}
function renderSuggestions() {
  el('suggestions').replaceChildren();const table=catalog.tables[0];
  if(inputMode==='discover'){
    for(const [title,description,question] of [['最近的订单','自动查找订单数据','查询最近的订单号'],['退款情况','了解退款业务数据','统计退款记录总数'],['员工考勤','查询员工出勤情况','统计员工考勤记录总数']]){
      const item=button('','suggestion',()=>fillQuestion(question));item.append(node('span','suggestion-icon','▤'),node('strong','',title),node('p','',description));el('suggestions').append(item);
    }
    return;
  }
  const suggestions=[['▥','统计记录数量',table?`了解 ${table.name} 的数据规模`:'从记录总量开始了解业务',()=>fillQuestion(table?`统计 ${table.name} 表的记录总数，结果列名为 total。`:'请根据我有权访问的数据表，确认需要统计哪张表的记录数量。')],['↗','分析业务趋势','先确认指标、时间范围与口径',()=>fillQuestion('我想分析业务趋势，请先帮我确认可用的时间字段和统计口径。')],['▤','探索数据结构',`查看 ${catalog.tables.length} 张授权表及字段`,()=>setView('catalog')]];
  for(const [icon,title,description,action] of suggestions){const item=button('','suggestion',action);item.append(node('span','suggestion-icon',icon),node('strong','',title),node('p','',description));el('suggestions').append(item);}
}
function fillQuestion(question) {el('question').value=question;el('question').focus();}
function renderCatalog() {
  const query=el('schema-search').value.toLowerCase();el('schema-grid').replaceChildren();
  for(const table of catalog.tables || []) {
    if(query && !JSON.stringify(table).toLowerCase().includes(query))continue;
    const card=node('details','schema-card');const summary=node('summary');summary.append(node('strong','',table.name),node('span','',`${table.columns.length} 个可查询字段`));if(table.description)summary.append(node('p','',table.description));
    const grid=node('table');const head=node('tr');for(const title of ['字段','类型','说明'])head.append(node('th','',title));grid.append(head);
    for(const column of table.columns){const row=node('tr');row.append(node('td','',column.name),node('td','',column.type || '—'),node('td','',column.description || '—'));grid.append(row);}
    const scroll=node('div','table-scroll');scroll.append(grid);card.append(summary,scroll);el('schema-grid').append(card);
  }
  if(!el('schema-grid').children.length)el('schema-grid').append(node('p','muted','没有找到匹配的授权数据表。'));
}
async function loadAdmin() {
  const data=await request('/api/admin/users');el('users-list').replaceChildren();
  for(const user of data.users) {
    const row=node('tr');const name=node('td');name.append(node('span','member-name',user.display_name),node('span','member-username',user.username));
    const status=node('td');status.append(node('span',user.enabled?'enabled-tag':'enabled-tag disabled-tag',user.enabled?'已启用':'已停用'));
    const access=node('td');access.append(node('span',user.agent_access?'enabled-tag':'enabled-tag disabled-tag',user.agent_access?'允许使用':'未授权'));
    const operation=node('td');operation.append(button('编辑权限','text-button',()=>openUser(user)));row.append(name,node('td','',user.role),status,access,operation);el('users-list').append(row);
  }
  try {
    const schema=await request('/api/admin/catalog');el('permission-tables').replaceChildren();
    for(const table of schema.tables){const row=node('div','permission-row');const name=node('div');name.append(node('strong','',table.name),node('small','',`${table.columns.length} 个字段${table.description?' · '+table.description:''}`));const roles=node('input');roles.value=(table.allowed_roles || []).join(', ');roles.placeholder='允许的角色，例如：admin, user';roles.setAttribute('aria-label',`${table.name} 允许的角色`);row.append(name,roles,button('保存','secondary',async()=>{try {await request(`/api/admin/catalog/${encodeURIComponent(table.name)}`,{allowed_roles:roles.value.split(',').map(value=>value.trim()).filter(Boolean)});toast('数据权限已更新，已有查询需要重新生成。');await refreshAccount();}catch(error){toast(error.message);}}));el('permission-tables').append(row);}
  }catch(error){el('permission-tables').replaceChildren(node('p','panel-description',error.message));}
}
function openUser(user=null) {
  editingUser=user;el('user-form').reset();el('user-form-error').textContent='';el('user-form-title').textContent=user?'编辑账号与权限':'创建账号';
  el('account-username').value=user?.username || '';el('account-username').disabled=!!user;el('account-name').value=user?.display_name || '';
  const role=user?.role || 'user';
  if(![...el('account-role').options].some(option=>option.value===role))el('account-role').add(new Option(role,role));
  el('account-role').value=role;el('account-enabled').checked=user?.enabled ?? true;el('account-access').checked=user?.agent_access ?? true;
  el('account-password').required=!user;el('account-password-label').textContent=user?'重置密码（留空保留当前密码）':'初始密码';el('user-dialog').showModal();
}

el('login-form').onsubmit=async event=>{
  event.preventDefault();if(authSubmitting)return;el('login-error').textContent='';el('auth-notice').hidden=true;setAuthBusy(true);
  try{const data=await request('/api/auth/login',{username:el('username').value.trim(),password:el('password').value});authEpoch++;clearQuery();await applyAccount(data);el('password').value='';if(sessionID && canDiscover() && data.model_configured){try{await restoreSession(sessionID);}catch(_){sessionID='';remember();}}}
  catch(error){el('login-error').textContent=error.message;}
  finally{workspaceReady=!!account;controls();setAuthBusy(false);}
};
el('register-form').onsubmit=async event=>{
  event.preventDefault();if(authSubmitting)return;el('register-error').textContent='';
  const password=el('register-password').value;
  if(password!==el('register-confirm').value){el('register-error').textContent='两次输入的密码不一致。';return;}
  if([...password].length<12 || new TextEncoder().encode(password).length>72){el('register-error').textContent='密码至少需要 12 个字符，且总长度不能超过 72 字节。';return;}
  setAuthBusy(true);
  try{
    const data=await request('/api/auth/register',{username:el('register-username').value.trim(),display_name:el('register-name').value.trim(),password,confirm_password:el('register-confirm').value});
    el('register-form').reset();setAuthBusy(false);setAuthMode('login');
    el('username').value=data.user.username;el('auth-notice').textContent=data.message;el('auth-notice').hidden=false;el('password').focus();
  }catch(error){el('register-error').textContent=error.message;}
  finally{setAuthBusy(false);}
};
for(const item of document.querySelectorAll('[data-auth-tab]'))item.onclick=()=>{setAuthMode(item.dataset.authTab);el(item.dataset.authTab==='register'?'register-name':'username').focus();};
el('show-password').onclick=()=>{const show=el('password').type==='password';el('password').type=show?'text':'password';el('show-password').textContent=show?'隐藏':'显示';};
el('show-register-password').onclick=()=>{const show=el('register-password').type==='password';el('register-password').type=show?'text':'password';el('show-register-password').textContent=show?'隐藏':'显示';};
el('logout').onclick=async()=>{try{await request('/api/auth/logout',{});}catch(_){}showLogin();};
el('new-chat').onclick=()=>{lastDiscovery=null;sessionID='';remember();setInputMode('discover');clearQuery();setView('chat');loadSessions();el('question').focus();};
el('question-form').onsubmit=event=>{
  event.preventDefault();const question=el('question').value.trim();if(!question || busy || switchingSource || !canDiscover())return;
  submitDataQuestion(question);
};
el('question').onkeydown=event=>{if(event.key==='Enter' && !event.shiftKey && !event.isComposing){event.preventDefault();el('question-form').requestSubmit();}};
el('cancel-refine').onclick=()=>{refineID='';controls();};
el('refresh-sessions').onclick=()=>loadSessions();
el('refresh-permissions').onclick=()=>refreshAccount().catch(error=>toast(error.message));
el('schema-search').oninput=renderCatalog;
el('sidebar-toggle').onclick=()=>el('app').classList.toggle('sidebar-open');
el('toggle-inspector').onclick=()=>{if(window.innerWidth<=960)el('chat-view').classList.toggle('inspector-visible');else el('chat-view').classList.toggle('inspector-hidden');};
for(const item of document.querySelectorAll('[data-view]'))item.onclick=()=>setView(item.dataset.view);
for(const item of document.querySelectorAll('[data-admin-tab]'))item.onclick=()=>{for(const tab of document.querySelectorAll('[data-admin-tab]'))tab.classList.toggle('active',tab===item);el('users-panel').hidden=item.dataset.adminTab!=='users';el('permissions-panel').hidden=item.dataset.adminTab!=='permissions';};
el('create-user').onclick=()=>openUser();
for(const id of ['close-user-dialog','cancel-user-dialog'])el(id).onclick=()=>el('user-dialog').close();
el('account-role').onchange=()=>{if(el('account-role').value==='viewer')el('account-access').checked=false;};
el('user-form').onsubmit=async event=>{
  event.preventDefault();el('save-user').disabled=true;el('user-form-error').textContent='';
  const input={username:el('account-username').value.trim(),display_name:el('account-name').value.trim(),role:el('account-role').value,enabled:el('account-enabled').checked,agent_access:el('account-access').checked,password:el('account-password').value};
  try{await request(editingUser?`/api/admin/users/${encodeURIComponent(editingUser.username)}`:'/api/admin/users',input);el('user-dialog').close();if(editingUser?.id===account?.user.id && input.password){showLogin();toast('密码已更新，请重新登录。');return;}toast('账号与权限已保存。');await refreshAccount();if(account?.permissions.manage_users)await loadAdmin();}
  catch(error){el('user-form-error').textContent=error.message;}
  finally{el('save-user').disabled=false;}
};
window.addEventListener('resize',()=>{for(const [id,article] of cards){const canvas=article.querySelector('canvas');if(id===current?.query_id && canvas && !canvas.parentElement.hidden && current.analysis?.chart)drawChart(canvas,current.analysis.chart,Array.isArray(current.data)?current.data:current.data.rows || []);}});
(async()=>{
  try{const data=await request('/api/auth/me');await applyAccount(data);if(sessionID && canDiscover() && data.model_configured){try{await restoreSession(sessionID);}catch(_){sessionID='';remember();}}}
  catch(_){showLogin();}
  finally{workspaceReady=!!account;controls();}
})();
