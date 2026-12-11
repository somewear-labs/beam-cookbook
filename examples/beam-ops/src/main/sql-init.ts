import initSqlJs, { type SqlJsStatic } from 'sql.js';
import { readFileSync } from 'fs';

let sqlPromise: Promise<SqlJsStatic> | null = null;

export function getSqlJs(): Promise<SqlJsStatic> {
  if (!sqlPromise) {
    const wasmPath = require.resolve('sql.js/dist/sql-wasm.wasm');
    const wasmBinary = Uint8Array.from(readFileSync(wasmPath)).buffer;
    sqlPromise = initSqlJs({ wasmBinary });
  }
  return sqlPromise;
}
