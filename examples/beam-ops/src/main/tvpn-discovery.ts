import { isIPv4 } from 'node:net';
import type { EdgeTileLayer, TvpnEdgeNode, TvpnService } from '../shared/edge-api';

const PEER_API = 'http://127.0.0.1:9094/api/net/peer';
const STATUS_API = 'http://127.0.0.1:9094/api/status';
const LOOPBACK_HOST = '127.0.0.1';
const CATALOG_PATH = '/.well-known/tvpn/services';
const CAMERA_CONTROL_PATH = '/api/yolo/stream';
const CAMERA_FEEDS = { cam: 'Raw camera', yolo: 'YOLO overlay' } as const;
const REQUEST_TIMEOUT_MS = 3000;
const REMOTE_CATALOG_TIMEOUT_MS = 8000;
const CATALOG_GRACE_MS = 60000;

interface CatalogService {
  display: TvpnService;
  rtsp?: { url: string; transport: 'tcp' | 'udp' };
  tileTemplate?: string;
  cameraControlUrl?: URL;
}

interface PeerCatalog {
  address: string;
  name: string;
  catalogUrl: string;
  lastSuccess: number;
  catalogUnreachable?: boolean;
  services: Map<string, CatalogService>;
}

let catalogs = new Map<string, PeerCatalog>();
let pendingDiscovery: Promise<TvpnEdgeNode[]> | undefined;

export function getCatalogService(address: string, id: string): CatalogService | undefined {
  return catalogs.get(address)?.services.get(id);
}

function record(value: unknown): Record<string, unknown> {
  return value !== null && typeof value === 'object' ? value as Record<string, unknown> : {};
}

function nonemptyString(value: unknown): string | undefined {
  return typeof value === 'string' ? value.trim() || undefined : undefined;
}

function isTvpnAddress(address: string): boolean {
  if (!isIPv4(address)) return false;
  const [first, second] = address.split('.').map(Number);
  return first === 100 && second >= 64 && second <= 127;
}

function parseUrl(value: string | undefined): URL | undefined {
  if (!value) return;
  try {
    return new URL(value);
  } catch {
    return undefined;
  }
}

function readTileLayer(kind: string | undefined, template: string, attrs: Record<string, unknown>): EdgeTileLayer | undefined {
  if (kind !== 'map.tiles' && kind !== 'map.vector-tiles') return;
  if (!['{z}', '{x}', '{y}'].every(part => template.includes(part))) return;

  const sample = new URL(template.replaceAll('{z}', '0').replaceAll('{x}', '0').replaceAll('{y}', '0'));
  const format = kind === 'map.vector-tiles' || attrs.format === 'mvt' || attrs.format === 'pbf'
    || /\.(mvt|pbf)$/i.test(sample.pathname) ? 'vector' : 'raster';
  const declaredLayers = [
    attrs.sourceLayer,
    ...(Array.isArray(attrs.sourceLayers) ? attrs.sourceLayers : []),
    ...(Array.isArray(attrs.vector_layers) ? attrs.vector_layers.map(layer => record(layer).id) : [])
  ].map(nonemptyString).filter((name): name is string => name !== undefined);
  // Apex Tile Server's contour endpoint encodes its features in the contours MVT layer.
  if (format === 'vector' && declaredLayers.length === 0 && sample.pathname.startsWith('/mvt/contours/')) {
    declaredLayers.push('contours');
  }

  const zoom = (value: unknown) => typeof value === 'number' && Number.isInteger(value)
    && value >= 0 && value <= 24 ? value : undefined;
  const minzoom = zoom(attrs.minZoom ?? attrs.minzoom);
  const maxzoom = zoom(attrs.maxZoom ?? attrs.maxzoom);
  const bounds = attrs.bounds;
  return {
    format,
    scheme: attrs.scheme === 'tms' ? 'tms' : 'xyz',
    tileSize: attrs.tileSize === 512 ? 512 : undefined,
    minzoom,
    maxzoom: maxzoom !== undefined && (minzoom === undefined || maxzoom >= minzoom) ? maxzoom : undefined,
    bounds: Array.isArray(bounds) && bounds.length === 4
      && bounds.every(n => typeof n === 'number' && Number.isFinite(n))
      && bounds[0] >= -180 && bounds[2] <= 180 && bounds[0] < bounds[2]
      && bounds[1] >= -90 && bounds[3] <= 90 && bounds[1] < bounds[3]
      ? [bounds[0], bounds[1], bounds[2], bounds[3]] : undefined,
    attribution: nonemptyString(attrs.attribution),
    sourceLayers: [...new Set(declaredLayers)]
  };
}

function parseService(entry: unknown, address: string, catalogHost: string): CatalogService | undefined {
  const service = record(entry);
  const id = nonemptyString(service.id);
  if (!id) return;
  const kind = nonemptyString(service.kind);
  const uri = parseUrl(nonemptyString(service.uri));
  // The local catalog can advertise its VPN IP even when reaching it on this host requires loopback.
  if (uri?.hostname === address && uri.port === '7447' && uri.protocol === 'http:') uri.hostname = catalogHost;
  const template = nonemptyString(service.uriTemplate) ?? nonemptyString(service.uri);
  const tileUrl = parseUrl(template);
  const isVideo = uri?.protocol === 'rtsp:' || service.type === '_rtsp._tcp';
  const rtsp = isVideo && uri?.protocol === 'rtsp:' && [address, catalogHost].includes(uri.hostname) ? {
    url: uri.href,
    transport: Array.isArray(service.transport) && !service.transport.includes('tcp')
      && service.transport.includes('udp') ? 'udp' as const : 'tcp' as const
  } : undefined;
  const layer = template && tileUrl && [address, catalogHost].includes(tileUrl.hostname) && !tileUrl.username && !tileUrl.password
    && (tileUrl.protocol === 'http:' || tileUrl.protocol === 'https:')
    ? readTileLayer(kind, template, record(service.attrs)) : undefined;

  return {
    rtsp,
    tileTemplate: layer ? template : undefined,
    display: {
      id,
      name: nonemptyString(service.name) ?? id,
      status: nonemptyString(service.status),
      kind,
      video: isVideo,
      link: !isVideo && !layer && uri && !uri.username && !uri.password
        && (uri.protocol === 'http:' || uri.protocol === 'https:') ? uri.href : undefined,
      endpoint: uri && !uri.username && !uri.password
        && (uri.protocol === 'ws:' || uri.protocol === 'wss:') ? uri.href : undefined,
      layer
    }
  };
}

async function readJson(url: string, timeoutMs = REQUEST_TIMEOUT_MS): Promise<Record<string, unknown>> {
  const response = await fetch(url, {
    redirect: 'error',
    signal: AbortSignal.timeout(timeoutMs)
  });
  if (!response.ok) {
    await response.body?.cancel();
    throw new Error(`Discovery request failed: HTTP ${response.status}`);
  }
  return record(await response.json());
}

async function attachCameraControls(
  entries: unknown[],
  services: Map<string, CatalogService>,
  address: string,
  catalogHost: string
): Promise<void> {
  const streams = [...services.values()].filter(service => service.rtsp);
  const streamFor = (feed: string) => streams.find(service =>
    service.rtsp && new URL(service.rtsp.url).pathname === `/${feed}`
  );
  const docs = entries.map(entry => {
    const service = record(entry);
    return parseUrl(nonemptyString(record(service.attrs).openapi) ?? nonemptyString(service.uri));
  }).find(url => url && ['http:', 'https:'].includes(url.protocol) && [address, catalogHost].includes(url.hostname)
    && !url.username && !url.password && url.pathname === '/api-docs');
  if (!docs && !streamFor('cam') && !streamFor('yolo')) return;
  const docsUrl = docs ?? new URL(`http://${catalogHost}:8091/api-docs`);
  const spec = await readJson(docsUrl.href).catch(() => null);
  const path = record(record(spec?.paths)[CAMERA_CONTROL_PATH]);
  if (!path.get || !path.put || !Array.isArray(path.parameters)) return;
  const selector = path.parameters.map(record).find(parameter => parameter.name === 'feed' && parameter.in === 'query');
  const feeds = selector?.enum;
  if (!Array.isArray(feeds)) return;

  const template = streamFor('cam')?.rtsp ?? streamFor('yolo')?.rtsp;
  for (const [feed, name] of Object.entries(CAMERA_FEEDS)) {
    if (!feeds.includes(feed)) continue;
    const controlUrl = new URL(CAMERA_CONTROL_PATH, docsUrl);
    controlUrl.searchParams.set('feed', feed);
    const existing = streamFor(feed);
    if (existing) {
      existing.cameraControlUrl = controlUrl;
      existing.display.cameraControl = true;
      continue;
    }

    // The API can expose a stopped feed that the RTSP catalog does not list.
    const url = template && new URL(`/${feed}`, template.url);
    let id = `camera-control:${feed}`;
    while (services.has(id)) id = `_${id}`;
    services.set(id, {
      display: { id, name, video: Boolean(url), cameraControl: true },
      rtsp: url && template ? { url: url.href, transport: template.transport } : undefined,
      cameraControlUrl: controlUrl
    });
  }
}

export async function cameraStreamState(address: string, serviceId: string, enabled?: boolean): Promise<boolean> {
  const url = getCatalogService(address, serviceId)?.cameraControlUrl;
  if (!url) throw new Error('Camera control is unavailable');
  let response: Response;
  try {
    response = await fetch(url, {
      method: enabled === undefined ? 'GET' : 'PUT',
      headers: enabled === undefined ? undefined : { 'Content-Type': 'application/json' },
      body: enabled === undefined ? undefined : JSON.stringify({ enabled }),
      redirect: 'error',
      signal: AbortSignal.timeout(10000)
    });
  } catch (error) {
    throw new Error(error instanceof Error && error.name === 'TimeoutError'
      ? 'Camera control timed out' : 'Cannot reach camera control');
  }
  if (!response.ok) {
    await response.body?.cancel();
    throw new Error(`Camera control returned HTTP ${response.status}`);
  }
  const state = record(await response.json().catch(() => null)).enabled;
  if (typeof state !== 'boolean') throw new Error('Camera control returned an invalid state');
  if (enabled !== undefined && state !== enabled) throw new Error('Camera control did not confirm the requested state');
  return state;
}

async function readCatalog(address: string, peerName: string, catalogHost = address): Promise<PeerCatalog | null> {
  const catalogUrl = `http://${catalogHost}:7447${CATALOG_PATH}`;
  try {
    const timeout = catalogHost === LOOPBACK_HOST ? REQUEST_TIMEOUT_MS : REMOTE_CATALOG_TIMEOUT_MS;
    const catalog = await readJson(catalogUrl, timeout);
    if (!Array.isArray(catalog.services)) return null;

    const services = new Map<string, CatalogService>();
    for (const entry of catalog.services) {
      const service = parseService(entry, address, catalogHost);
      if (service) services.set(service.display.id, service);
    }
    await attachCameraControls(catalog.services, services, address, catalogHost);
    return {
      address,
      name: nonemptyString(record(catalog.peer).name) ?? peerName,
      catalogUrl,
      lastSuccess: Date.now(),
      services
    };
  } catch {
    return null;
  }
}

async function discoverLocalCatalog(): Promise<PeerCatalog | null> {
  const result = await readJson(STATUS_API).catch(() => null);
  const address = nonemptyString(record(result?.status).overlayAddress);
  if (!address || !isTvpnAddress(address)) return null;
  return await readCatalog(address, 'Local device', LOOPBACK_HOST) ?? readCatalog(address, 'Local device');
}

async function discoverPeerCatalogs(): Promise<PeerCatalog[]> {
  const result = await readJson(PEER_API);
  if (!Array.isArray(result.peers)) throw new Error('Invalid TVPN peer list');

  const peers = new Map<string, string>();
  for (const entry of result.peers) {
    const peer = record(entry);
    const address = nonemptyString(peer.overlayAddress);
    if (!address || !isTvpnAddress(address) || peers.has(address)) continue;
    peers.set(address, nonemptyString(peer.identityName) ?? nonemptyString(peer.hostname) ?? address);
  }

  const results = await Promise.all([...peers].map(async ([address, name]) => {
    const fresh = await readCatalog(address, name);
    if (fresh) return fresh;
    const previous = catalogs.get(address);
    if (previous && Date.now() - previous.lastSuccess < CATALOG_GRACE_MS) {
      return { ...previous, catalogUnreachable: true };
    }
    return null;
  }));
  return results.filter((node): node is PeerCatalog => node !== null);
}

async function refreshCatalogs(): Promise<TvpnEdgeNode[]> {
  const [local, remote] = await Promise.all([discoverLocalCatalog(), discoverPeerCatalogs().catch(() => [])]);
  const peers = remote.filter(node => node.address !== local?.address)
    .sort((a, b) => a.name.localeCompare(b.name) || a.address.localeCompare(b.address));
  const nodes = local ? [local, ...peers] : peers;
  catalogs = new Map(nodes.map(node => [node.address, node]));
  return nodes
    .map(({ address, name, catalogUrl, catalogUnreachable, services }) => ({
      address, name, catalogUrl, catalogUnreachable, services: [...services.values()].map(service => service.display)
    }));
}

export function discoverTvpnEdgeNodes(): Promise<TvpnEdgeNode[]> {
  pendingDiscovery ??= refreshCatalogs().finally(() => { pendingDiscovery = undefined; });
  return pendingDiscovery;
}
