const fs=require('node:fs'),path=require('node:path');
const definitions={
 procurement:[['partial_receipts','采购有些货只收到一部分，列出净收货未足额的明细数'],['received_currency','采购各结算币种实际收货价值汇总'],['billed_currency','供应商已过账采购发票金额合计，排除作废'],['unused_suppliers','供应商主数据里从未下过单的数量'],['october_boundary','查询2026年9月采购订单总数，采用左闭右开月份'],['empty_sum_null','空集合采购发票金额合计保留空值'],['cancelled_count','采购已取消单据计数'],['zero_receipts','零数量收货事件计数']],
 lending:[['outstanding_principal','各币种贷款本金还有多少没有偿付'],['historical_principal','2026年9月1日贷款历史快照本金余额按币种汇总'],['settled_payments','实际成功还款流水按原币合计'],['late_payment_events','至少核销一笔逾期分期的成功还款笔数去重'],['borrowers_without_loans','借款人档案中没有签订任何合同的人数'],['empty_average_null','不存在合同的平均利息应为NULL'],['active_loans','有效贷款合同条数'],['closed_balance_check','核查已结清合同余额非零的异常']],
 telemetry:[['duplicate_deliveries','电表原始消息重复投递次数，按事件键识别'],['unknown_normalized_values','有效逻辑电表记录中无法归一单位或数值缺失的数量'],['measured_zero_values','去重有效电表记录归一后确定为零的数量'],['historical_energy_cost','按历史费率计价权威日用量，原币汇总成本'],['dst_utc_window','统计夏令时回拨附近UTC 2026年11月1日7点至9点有效逻辑电表条数'],['bigint_identity','查找原始电表记录的最大完整整数标识'],['missing_daily_usage','日用量缺测数量'],['zero_daily_usage','日用量实测零消耗记录数量']],
};
for(const [name,items]of Object.entries(definitions)){
 const dir=`data/testlab-v2/sqlagent_lab_v2_${name}`;
 const catalog=JSON.parse(fs.readFileSync(path.join(dir,'catalog.json'))),cases=JSON.parse(fs.readFileSync(path.join(dir,'cases.json'))),reference=JSON.parse(fs.readFileSync(path.join(dir,'reference-cases.json')));
 const seeds=items.map(([id,question])=>{const c=reference.find(x=>x.id===id);let sql=c.reference_sql;
  if(id==='october_boundary')sql=sql.replaceAll('2026-10-01','2026-09-01').replaceAll('2026-11-01','2026-10-01');
  if(id==='historical_principal')sql=sql.replaceAll('2026-10-01','2026-09-01');
  if(id==='dst_utc_window')sql=sql.replaceAll('08:00:00','07:00:00').replaceAll('10:00:00','09:00:00');
  return{role:'admin',example:{query_id:'seed_'+name+'_'+id,question,sql,tables:c.expected_tables.map(table=>({table,columns:catalog.tables.find(t=>t.name===table).columns.map(c=>c.name),purpose:'已审核历史查询模式；新问题必须替换日期和筛选，不复用旧结果'}))}};
 });
 const recall=items.slice(0,6).map(([id])=>({...cases.find(c=>c.id===id),expected_example_ids:['seed_'+name+'_'+id]}));
 fs.writeFileSync(path.join(dir,'memory.json'),JSON.stringify(seeds,null,2));fs.writeFileSync(path.join(dir,'memory-cases.json'),JSON.stringify(recall,null,2));
 console.log(`${name}: ${seeds.length} reviewed pattern seeds, ${recall.length} labeled recall questions; no exact question duplication`);
}
