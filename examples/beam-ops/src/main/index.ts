import { randomUUID } from 'node:crypto';
import { mkdir, rm, writeFile } from 'node:fs/promises';
import { createServer } from 'node:http';
import { dirname, join, relative, resolve } from 'node:path';
import express from 'express';
import { mountTileRoutes, stopTileServer, switchMbtiles } from './tile-server';
import { setupRpcHandlers, stopRpc } from './rpc';
import { listLayers, upsertLayer, removeLayer, closeLayerStore } from './layer-store';
import { setupBeamHandlers, stopBeamHandlers, cleanupClientTails } from './beam-ipc';
import { setupEdgeComputeHandlers, stopEdgeCompute } from './edge-compute';
import { cameraStreamState, discoverTvpnEdgeNodes } from './tvpn-discovery';
import { edgeThumbnail, edgeTile } from './edge-media';
import { closeEdgeViewer, setupEdgeVideoHandlers, stopEdgeVideo } from './edge-video';
import { attachBridge, bridge } from './web-bridge';
import { appRoot, dataDir } from './paths';

const host = '127.0.0.1';
const port = Number(process.env.PORT ?? 4173);
const mbtilesPath = resolve(appRoot, process.env.MBTILES_PATH ?? 'tiles/hood-river.mbtiles');
const uploadRoot = join(dataDir, 'layers');
const uploadType = 'application/octet-stream';
const maxUploadSize = 256 * 1024 * 1024;

function isLocalHost(value: string | undefined): boolean {
  return value === `${host}:${port}` || value === `localhost:${port}`;
}

function isLocalOrigin(requestHost: string | undefined, origin: string | undefined): boolean {
  return isLocalHost(requestHost) && origin === `http://${requestHost}`;
}

async function start(): Promise<void> {
  if (!Number.isInteger(port) || port < 1 || port > 65535) throw new Error('Invalid PORT');

  const app = express();
  app.disable('x-powered-by');
  app.use((request, response, next) => {
    if (!isLocalHost(request.headers.host)) {
      response.sendStatus(403);
      return;
    }
    response.set('X-Content-Type-Options', 'nosniff');
    response.set('X-Frame-Options', 'DENY');
    next();
  });

  const server = createServer(app);
  const closeBridge = attachBridge(server, isLocalOrigin, client => {
    cleanupClientTails(client.id);
    closeEdgeViewer(client.id);
    stopRpc(client.id);
  });

  bridge.handle('config:mapbox-token', () => {
    const token = process.env.MAPBOX_ACCESS_TOKEN;
    return token?.startsWith('pk.') ? token : null;
  });
  bridge.handle('edge:discover-tvpn', () => discoverTvpnEdgeNodes());
  bridge.handle('edge:thumbnail', (_event, address: string, serviceId: string) => edgeThumbnail(address, serviceId));
  bridge.handle('edge:camera-state', (_event, address: string, serviceId: string) => cameraStreamState(address, serviceId));
  bridge.handle('edge:set-camera-enabled', (_event, address: string, serviceId: string, enabled: unknown) => {
    if (typeof enabled !== 'boolean') throw new Error('Invalid camera state');
    return cameraStreamState(address, serviceId, enabled);
  });
  bridge.handle('edge:tile', async (_event, address: string, serviceId: string, z: number, x: number, y: number) => {
    const tile = await edgeTile(address, serviceId, z, x, y);
    return tile ? Buffer.from(tile).toString('base64') : null;
  });

  bridge.handle('tiles:load', async (_event, filePath: string) => {
    if (!(await listLayers()).some(layer => layer.filePath === filePath)) {
      throw new Error('Map layer is not saved');
    }
    return switchMbtiles(filePath);
  });
  bridge.handle('layers:list', () => listLayers());
  bridge.handle('layers:remove', async (_event, filePath: string) => {
    if (!(await listLayers()).some(layer => layer.filePath === filePath)) return;
    await removeLayer(filePath);
    const directory = dirname(filePath);
    if (dirname(directory) === uploadRoot && /^[0-9a-f-]{36}$/.test(relative(uploadRoot, directory))) {
      await rm(directory, { recursive: true, force: true }).catch(console.error);
    }
  });

  app.post('/api/layers/upload', (request, response, next) => {
    if (!isLocalOrigin(request.headers.host, request.headers.origin)) {
      response.sendStatus(403);
      return;
    }
    if (!request.is(uploadType)) {
      response.sendStatus(415);
      return;
    }
    next();
  }, express.raw({ type: uploadType, limit: maxUploadSize, inflate: false }), async (request, response) => {
    const name = request.query.name;
    if (typeof name !== 'string' || !/^[^/\\\x00-\x1f]{1,200}\.mbtiles$/i.test(name) || !Buffer.isBuffer(request.body)) {
      response.status(400).json({ error: 'Select an MBTiles file' });
      return;
    }
    const directory = join(uploadRoot, randomUUID());
    const filePath = join(directory, name);
    try {
      await mkdir(directory, { recursive: true });
      await writeFile(filePath, request.body);
      const metadata = await switchMbtiles(filePath, layer => upsertLayer({
        filePath,
        name: layer.name,
        centerLng: layer.center?.[0] ?? null,
        centerLat: layer.center?.[1] ?? null,
        zoom: layer.zoom
      }));
      response.status(201).json({ filePath, ...metadata });
    } catch (error) {
      await rm(directory, { recursive: true, force: true }).catch(console.error);
      console.error('[Beam Ops] MBTiles import failed:', error);
      response.status(400).json({ error: 'Could not import the MBTiles file' });
    }
  });

  setupBeamHandlers();
  setupRpcHandlers();
  setupEdgeComputeHandlers();
  setupEdgeVideoHandlers();
  mountTileRoutes(app);

  try {
    await switchMbtiles(mbtilesPath);
  } catch {
    console.warn('[Beam Ops] Could not open the default tiles:', mbtilesPath);
  }

  let closeVite: (() => Promise<void>) | undefined;
  if (process.argv.includes('--dev')) {
    const { createServer: createViteServer } = await import('vite');
    const vite = await createViteServer({ server: { middlewareMode: true, hmr: { server } } });
    app.use(vite.middlewares);
    closeVite = () => vite.close();
  } else {
    app.use(express.static(join(appRoot, 'dist/client')));
  }

  server.listen(port, host, () => console.log(`Beam Ops is running at http://${host}:${port}`));
  server.on('error', error => {
    console.error('[Beam Ops] Server failed:', error);
    shutdown(1);
  });

  function shutdown(status: number): void {
    closeBridge();
    void closeVite?.();
    stopBeamHandlers();
    stopRpc();
    stopEdgeCompute();
    stopEdgeVideo();
    stopTileServer();
    closeLayerStore();
    server.close(() => process.exit(status));
    server.closeAllConnections();
  }
  process.once('SIGINT', () => shutdown(0));
  process.once('SIGTERM', () => shutdown(0));
}

start().catch(error => {
  console.error('[Beam Ops] Startup failed:', error);
  process.exit(1);
});
