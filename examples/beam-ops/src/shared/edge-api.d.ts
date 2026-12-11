export interface EdgeTileLayer {
  format: 'raster' | 'vector';
  scheme: 'xyz' | 'tms';
  tileSize?: number;
  minzoom?: number;
  maxzoom?: number;
  bounds?: [number, number, number, number];
  attribution?: string;
  sourceLayers: string[];
}

export interface TvpnService {
  id: string;
  name: string;
  status?: string;
  kind?: string;
  video?: boolean;
  cameraControl?: boolean;
  link?: string;
  endpoint?: string;
  layer?: EdgeTileLayer;
}

export interface TvpnEdgeNode {
  address: string;
  name: string;
  catalogUrl: string;
  catalogUnreachable?: boolean;
  services: TvpnService[];
}

export interface EdgeConfig {
  port: number;
  workspaceId: number;
}

export interface EdgeApi {
  discoverTvpn: () => Promise<TvpnEdgeNode[]>;
  thumbnail: (address: string, serviceId: string) => Promise<string | null>;
  cameraState: (address: string, serviceId: string) => Promise<boolean>;
  setCameraEnabled: (address: string, serviceId: string, enabled: boolean) => Promise<boolean>;
  watchVideo: (
    address: string,
    serviceId: string,
    onFrame: (frame: ArrayBuffer) => Promise<void>,
    onEnd: () => void
  ) => () => void;
  tile: (address: string, serviceId: string, z: number, x: number, y: number) => Promise<Uint8Array | null>;
  loadConfig: () => Promise<EdgeConfig>;
  status: () => Promise<{ running: boolean }>;
  start: (port: number, workspaceId: number) => Promise<void>;
  stop: () => Promise<void>;
  onOutput: (callback: (line: string) => void) => () => void;
  onExit: (callback: (code: number | null) => void) => () => void;
  onError: (callback: (message: string) => void) => () => void;
}

declare global {
  interface Window {
    edgeApi: EdgeApi;
  }
}
