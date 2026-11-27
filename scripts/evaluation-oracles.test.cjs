const { test } = require('node:test');
const assert = require('node:assert/strict');
const { clarificationPass } = require('./evaluation-oracles.cjs');

test('business clarification must match an independently reviewed oracle', () => {
  assert.equal(clarificationPass({ id: 'missing_tax' }, { status: 'need_clarification', answer: '你喜欢什么颜色？' }), false);
  assert.equal(clarificationPass({ id: 'missing_tax' }, { status: 'need_clarification', answer: '请补充适用税率与扣除规则。' }), true);
  assert.equal(clarificationPass({ id: 'unlabelled' }, { status: 'need_clarification', answer: '请补充信息。' }), false);
  assert.equal(clarificationPass({ id: 'missing_tax' }, { status: 'unavailable', answer: '税费模型不可用' }), false);
  assert.equal(clarificationPass({ clarification_required_terms: [['税'], ['规则', '口径']], clarification_forbidden_terms: ['假设为零'] }, { status: 'need_clarification', answer: '税费规则是否假设为零？' }), false);
});
