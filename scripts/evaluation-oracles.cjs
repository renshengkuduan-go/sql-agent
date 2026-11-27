const oracles = require('../internal/testlab/clarification_oracles.json');

function clarificationOracle(item) {
  return item.clarification_required_terms || oracles[item.reference || item.id];
}

// AND between groups, OR within each reviewed group. Missing labels never pass.
function clarificationPass(item, response) {
  const groups = clarificationOracle(item);
  const text = String(response.answer || '').toLowerCase();
  return response.status === 'need_clarification' && text.trim().length > 0 &&
    Array.isArray(groups) && groups.length > 0 &&
    groups.every(group => Array.isArray(group) && group.some(term =>
      typeof term === 'string' && term.trim() && text.includes(term.toLowerCase()))) &&
    !(item.clarification_forbidden_terms || []).some(term => term.trim() && text.includes(term.toLowerCase()));
}

module.exports = { clarificationPass, clarificationOracle };
