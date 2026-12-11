import { bridge } from './web-bridge';
import { spawn, ChildProcess } from 'child_process';
import * as os from 'os';
import * as path from 'path';
import * as fs from 'fs';
import { dataDir } from './paths';
import type { EdgeConfig } from '../shared/edge-api';

const DEFAULT_CONFIG: EdgeConfig = { port: 8080, workspaceId: 0 };

function getConfigPath(): string {
  return path.join(dataDir, 'edge-compute.json');
}

function loadConfig(): EdgeConfig {
  try {
    return { ...DEFAULT_CONFIG, ...JSON.parse(fs.readFileSync(getConfigPath(), 'utf-8')) };
  } catch {
    return { ...DEFAULT_CONFIG };
  }
}

function saveConfig(cfg: EdgeConfig): void {
  fs.mkdirSync(dataDir, { recursive: true });
  fs.writeFileSync(getConfigPath(), JSON.stringify(cfg, null, 2));
}

function getRpcBin(): string {
  return path.join(os.homedir(), 'bin', 'rpc');
}

const ANSI_RE = /\x1B\[[0-9;]*[mGKHFJA-Za-z]|\x1B[()][AB01]/g;

let child: ChildProcess | null = null;
let currentSession = 0;
let pendingDeath: Promise<void> = Promise.resolve();

function killChild(): void {
  if (!child) return;
  const dying = child;
  child = null;
  currentSession++;
  pendingDeath = new Promise((resolve) => {
    let settled = false;
    const finish = () => { if (!settled) { settled = true; resolve(); } };
    dying.once('close', finish);
    dying.kill('SIGKILL');
    setTimeout(finish, 800);
  });
}

export function setupEdgeComputeHandlers(): void {

  bridge.handle('edge:load-config', () => loadConfig());

  bridge.handle('edge:status', () => ({ running: child !== null }));

  bridge.handle('edge:start', async (event, port: number, workspaceId: number) => {
    killChild();
    await pendingDeath;
    const session = ++currentSession;

    saveConfig({ port, workspaceId });

    const args = ['server', '--port', String(port)];
    child = spawn(getRpcBin(), args, { stdio: ['ignore', 'pipe', 'pipe'] });

    const push = (buf: Buffer) => {
      if (session !== currentSession || event.sender.isDestroyed()) return;
      for (const raw of buf.toString().split('\n')) {
        const line = raw.replace(ANSI_RE, '').trimEnd();
        if (line) event.sender.send('edge:output', line);
      }
    };

    child.stdout?.on('data', push);
    child.stderr?.on('data', push);

    child.on('close', (code) => {
      if (session !== currentSession) return;
      child = null;
      if (!event.sender.isDestroyed()) event.sender.send('edge:exit', code);
    });

    child.on('error', (err) => {
      if (session !== currentSession) return;
      child = null;
      if (!event.sender.isDestroyed()) event.sender.send('edge:error', err.message);
    });
  });

  bridge.handle('edge:stop', () => { killChild(); });
}

export function stopEdgeCompute(): void {
  child?.kill('SIGKILL');
  child = null;
}
