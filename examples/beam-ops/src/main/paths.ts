import { homedir } from 'node:os';
import { join, resolve } from 'node:path';

// The compiled entry point lives under dist/server.
export const appRoot = resolve(__dirname, '../..');
export const cookbookRoot = resolve(process.env.BEAM_COOKBOOK_ROOT ?? join(appRoot, '../..'));

const defaultDataHome = process.platform === 'darwin'
  ? join(homedir(), 'Library', 'Application Support')
  : process.platform === 'win32'
    ? process.env.APPDATA ?? join(homedir(), 'AppData', 'Roaming')
    : process.env.XDG_CONFIG_HOME ?? join(homedir(), '.config');

// Reuse the existing Beam Ops settings on desktop installations.
export const dataDir = resolve(process.env.BEAM_OPS_DATA_DIR ?? join(defaultDataHome, 'beam-ops'));
