import maplibregl from 'maplibre-gl';
import type { EdgeTileLayer } from '../../../shared/edge-api';

export interface ActiveEdgeLayer extends EdgeTileLayer {
  address: string;
  serviceId: string;
}

const SOURCE_PREFIX = 'tvpn-tiles:';
const PROTOCOL = 'tvpn-tiles://';
const EMPTY_PNG = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAACklEQVR4nGMAAQAABQABDQottAAAAABJRU5ErkJggg==';

export function edgeLayerKey(address: string, id: string): string {
  return JSON.stringify([address, id]);
}

export function registerEdgeTileProtocol(): () => void {
  maplibregl.addProtocol('tvpn-tiles', async ({ url }, controller) => {
    const match = /^tvpn-tiles:\/\/([^/]+)\/(raster|vector)\/([^/]+)\/(\d+)\/(\d+)\/(\d+)$/.exec(url);
    if (!match) throw new Error('Invalid edge tile URL');
    const [, address, format, id, z, x, y] = match;
    controller.signal.throwIfAborted();
    const tile = await window.edgeApi.tile(address, decodeURIComponent(id), Number(z), Number(x), Number(y));
    controller.signal.throwIfAborted();
    if (tile?.byteLength) return { data: Uint8Array.from(tile).buffer };
    const data = format === 'vector' ? new ArrayBuffer(0) : Uint8Array.from(atob(EMPTY_PNG), c => c.charCodeAt(0)).buffer;
    return { data };
  });
  return () => maplibregl.removeProtocol('tvpn-tiles');
}

function escapeAttribution(value: string | undefined): string | undefined {
  return value?.replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;');
}

export function syncEdgeLayers(map: maplibregl.Map, layers: ActiveEdgeLayer[]): void {
  if (!map.getLayer('basemap')) return;
  const style = map.getStyle();

  const desired = new Map(layers.map(layer => [SOURCE_PREFIX + edgeLayerKey(layer.address, layer.serviceId), layer]));
  for (const id of Object.keys(style.sources)) {
    if (!id.startsWith(SOURCE_PREFIX) || desired.has(id)) continue;
    for (const layer of style.layers) {
      if ('source' in layer && layer.source === id) map.removeLayer(layer.id);
    }
    map.removeSource(id);
  }

  const before = map.getLayer('map-tracks-halo') ? 'map-tracks-halo' : undefined;
  for (const [id, layer] of desired) {
    if (map.getSource(id)) continue;
    const tiles = [`${PROTOCOL}${layer.address}/${layer.format}/${encodeURIComponent(layer.serviceId)}/{z}/{x}/{y}`];
    const options = {
      tiles,
      scheme: layer.scheme,
      minzoom: layer.minzoom ?? 0,
      maxzoom: layer.maxzoom ?? Math.max(22, layer.minzoom ?? 0),
      ...(layer.bounds && { bounds: layer.bounds }),
      ...(layer.attribution && { attribution: escapeAttribution(layer.attribution) })
    };
    if (layer.format === 'raster') {
      map.addSource(id, { ...options, type: 'raster', tileSize: layer.tileSize ?? 256 });
      map.addLayer({ id, type: 'raster', source: id }, before);
      continue;
    }

    map.addSource(id, { ...options, type: 'vector' });
    for (const [index, name] of layer.sourceLayers.entries()) {
      const source = { source: id, 'source-layer': name };
      map.addLayer({
        ...source, id: `${id}:${index}:fill`, type: 'fill',
        filter: ['==', ['geometry-type'], 'Polygon'],
        paint: { 'fill-color': '#55cce4', 'fill-opacity': 0.22 }
      }, before);
      map.addLayer({
        ...source, id: `${id}:${index}:line`, type: 'line',
        paint: { 'line-color': '#72d8ed', 'line-width': 1.5 }
      }, before);
      map.addLayer({
        ...source, id: `${id}:${index}:point`, type: 'circle',
        filter: ['==', ['geometry-type'], 'Point'],
        paint: { 'circle-color': '#72d8ed', 'circle-radius': 3 }
      }, before);
    }
  }
}
