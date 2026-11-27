// Loaded before the pinned MCP entry. Never patch the shared npm cache.
import {pathToFileURL} from 'node:url';
import path from 'node:path';
const configURL = pathToFileURL(path.join(path.dirname(process.argv[1]), 'src/config/index.js'));
const {mcpConfig} = await import(configURL.href);
// mysql2 otherwise rounds BIGINT through Number before JSON serialization.
// Small integers retain their numeric type; unsafe integers are serialized as
// exact JSON number literals, so Go's UseNumber can preserve every digit.
mcpConfig.mysql.typeCast = (field, next) => {
  if (field.type !== 'LONGLONG') return next();
  const raw = field.string();
  if (raw === null) return null;
  if (!/^-?\d+$/.test(raw)) throw new Error('Invalid MySQL integer');
  const number = Number(raw);
  if (Number.isSafeInteger(number)) return number;
  if (typeof JSON.rawJSON !== 'function') throw new Error('Exact large integers require Node.js 22 or newer');
  return JSON.rawJSON(raw);
};
// These two options are ignored by mysql2 and emitted warnings on every start.
delete mcpConfig.mysql.acquireTimeout;
delete mcpConfig.mysql.timeout;
mcpConfig.mysql.connectTimeout = 60000;
