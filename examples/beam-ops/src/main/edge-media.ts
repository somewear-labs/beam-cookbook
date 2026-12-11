import { execFile, spawn } from 'node:child_process';
import { existsSync } from 'node:fs';
import { getCatalogService } from './tvpn-discovery';

const CAPTURE_INTERVAL_MS = 15000;
const MAX_CAPTURES = 3;
const MAX_WAITING_CAPTURES = 32;
const MAX_TILE_BYTES = 4 * 1024 * 1024;
const MAX_VIDEO_FRAME_BYTES = 2 * 1024 * 1024;
const VIDEO_TIMEOUT_MS = 10000;
const ffmpeg = ['/opt/homebrew/bin/ffmpeg', '/usr/local/bin/ffmpeg', '/usr/bin/ffmpeg'].find(existsSync) ?? 'ffmpeg';

interface Capture {
  expires: number;
  result: Promise<string | null>;
}

const captures = new Map<string, Capture>();
const queue: Array<() => void> = [];
let running = 0;

function rtspInput({ url, transport }: { url: string; transport: 'tcp' | 'udp' }): string[] {
  return [
    '-nostdin', '-loglevel', 'error', '-rtsp_transport', transport,
    '-protocol_whitelist', 'rtsp,tcp,udp,rtp', '-i', url, '-map', '0:v:0'
  ];
}

export function edgeThumbnail(address: string, serviceId: string): Promise<string | null> {
  const service = getCatalogService(address, serviceId);
  if (!service?.rtsp || (!service.cameraControlUrl && service.display.status?.toLowerCase() === 'offline')) {
    return Promise.resolve(null);
  }
  const { url, transport } = service.rtsp;
  const key = JSON.stringify([url, transport]);
  const now = Date.now();
  for (const [id, capture] of captures) {
    if (capture.expires <= now) captures.delete(id);
  }
  const current = captures.get(key);
  if (current) return current.result;
  if (queue.length >= MAX_WAITING_CAPTURES) return Promise.resolve(null);

  const capture: Capture = { expires: Infinity, result: Promise.resolve(null) };
  capture.result = new Promise(resolve => {
    const run = () => {
      running++;
      execFile(ffmpeg, [
        ...rtspInput({ url, transport }), '-frames:v', '1',
        '-vf', 'scale=360:202:force_original_aspect_ratio=decrease:force_divisible_by=2',
        '-c:v', 'mjpeg', '-q:v', '5', '-f', 'image2pipe', 'pipe:1'
      ], { encoding: 'buffer', timeout: 7000, maxBuffer: 256 * 1024, killSignal: 'SIGKILL' }, (error, stdout) => {
        capture.expires = Date.now() + CAPTURE_INTERVAL_MS;
        resolve(!error && stdout.length ? `data:image/jpeg;base64,${stdout.toString('base64')}` : null);
        running--;
        queue.shift()?.();
      });
    };
    if (running < MAX_CAPTURES) run();
    else queue.push(run);
  });
  captures.set(key, capture);
  return capture.result;
}

export function openEdgeVideo(
  address: string,
  serviceId: string,
  onFrame: (frame: Uint8Array) => void,
  onEnd: () => void
): (() => void) | undefined {
  const stream = getCatalogService(address, serviceId)?.rtsp;
  if (!stream) return;

  const process = spawn(ffmpeg, [
    ...rtspInput(stream),
    '-vf', 'fps=20,scale=min(1600\\,iw):min(900\\,ih):force_original_aspect_ratio=decrease:force_divisible_by=2',
    '-c:v', 'mjpeg', '-q:v', '5', '-f', 'mpjpeg', 'pipe:1'
  ], { stdio: ['ignore', 'pipe', 'ignore'] });
  let buffer: Buffer = Buffer.alloc(0);
  let frameLength = 0;
  let stopped = false;

  const watchdog = setTimeout(end, VIDEO_TIMEOUT_MS);
  const stop = () => {
    if (stopped) return;
    stopped = true;
    clearTimeout(watchdog);
    process.stdout.destroy();
    process.kill('SIGKILL');
  };
  function end() {
    if (stopped) return;
    stop();
    onEnd();
  }

  process.once('error', end);
  process.once('close', end);
  process.stdout.on('data', (chunk: Buffer) => {
    buffer = buffer.length ? Buffer.concat([buffer, chunk]) : chunk;
    while (!stopped) {
      if (!frameLength) {
        const headerEnd = buffer.indexOf('\r\n\r\n');
        if (headerEnd === -1 && buffer.length <= 512) return;
        if (headerEnd === -1 || headerEnd > 512) return end();
        const length = /^Content-length:\s*(\d+)\r?$/im.exec(buffer.toString('ascii', 0, headerEnd));
        frameLength = Number(length?.[1]);
        if (!(frameLength > 0 && frameLength <= MAX_VIDEO_FRAME_BYTES)) return end();
        buffer = buffer.subarray(headerEnd + 4);
      }
      if (buffer.length < frameLength) return;
      const frame = buffer.subarray(0, frameLength);
      buffer = buffer.subarray(frameLength);
      frameLength = 0;
      watchdog.refresh();
      onFrame(frame);
    }
  });
  return stop;
}

export async function edgeTile(address: string, serviceId: string, z: number, x: number, y: number): Promise<Uint8Array | null> {
  const template = getCatalogService(address, serviceId)?.tileTemplate;
  if (!template || !Number.isInteger(z) || z < 0 || z > 24) return null;
  const width = 2 ** z;
  if (![x, y].every(n => Number.isInteger(n) && n >= 0 && n < width)) return null;

  const url = template.replaceAll('{z}', String(z)).replaceAll('{x}', String(x)).replaceAll('{y}', String(y));
  const response = await fetch(url, { redirect: 'error', signal: AbortSignal.timeout(5000) });
  if (response.status === 204 || response.status === 404) {
    await response.body?.cancel();
    return null;
  }
  if (!response.ok || !response.body) {
    await response.body?.cancel();
    throw new Error(`Tile request failed: HTTP ${response.status}`);
  }
  const chunks: Uint8Array[] = [];
  const reader = response.body.getReader();
  let size = 0;
  try {
    for (;;) {
      const { value, done } = await reader.read();
      if (done) break;
      size += value.byteLength;
      if (size > MAX_TILE_BYTES) {
        await reader.cancel();
        throw new Error('Tile exceeds size limit');
      }
      chunks.push(value);
    }
    return Buffer.concat(chunks, size);
  } finally {
    reader.releaseLock();
  }
}
