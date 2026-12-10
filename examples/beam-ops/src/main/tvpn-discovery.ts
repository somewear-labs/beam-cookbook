import { isIPv4 } from 'node:net';
import type { TvpnEdgeNode, TvpnService } from '../shared/edge-api';

const PEER_API = 'http://127.0.0.1:9094/api/net/peer';
const CATALOG_PATH = '/.well-known/tvpn/services';
const REQUEST_TIMEOUT_MS = 3000;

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

async function readJson(url: string): Promise<Record<string, unknown>> {
  const response = await fetch(url, {
    redirect: 'error',
    signal: AbortSignal.timeout(REQUEST_TIMEOUT_MS)
  });
  if (!response.ok) {
    await response.body?.cancel();
    throw new Error(`Discovery request failed: HTTP ${response.status}`);
  }
  return record(await response.json());
}

async function readCatalog(address: string, peerName: string): Promise<TvpnEdgeNode | null> {
  try {
    const catalog = await readJson(`http://${address}:7447${CATALOG_PATH}`);
    if (!Array.isArray(catalog.services)) return null;

    const services = new Map<string, TvpnService>();
    for (const entry of catalog.services) {
      const service = record(entry);
      const id = nonemptyString(service.id);
      if (!id) continue;
      services.set(id, {
        id,
        name: nonemptyString(service.name) ?? id,
        status: nonemptyString(service.status)
      });
    }
    return {
      address,
      name: nonemptyString(record(catalog.peer).name) ?? peerName,
      services: [...services.values()]
    };
  } catch {
    return null;
  }
}

export async function discoverTvpnEdgeNodes(): Promise<TvpnEdgeNode[]> {
  const result = await readJson(PEER_API);
  if (!Array.isArray(result.peers)) throw new Error('Invalid TVPN peer list');

  const peers = new Map<string, string>();
  for (const entry of result.peers) {
    const peer = record(entry);
    const address = nonemptyString(peer.overlayAddress);
    if (!address || !isTvpnAddress(address) || peers.has(address)) continue;
    peers.set(address, nonemptyString(peer.identityName) ?? nonemptyString(peer.hostname) ?? address);
  }

  const nodes = await Promise.all([...peers].map(([address, name]) => readCatalog(address, name)));
  return nodes.filter((node): node is TvpnEdgeNode => node !== null)
    .sort((a, b) => a.name.localeCompare(b.name) || a.address.localeCompare(b.address));
}
