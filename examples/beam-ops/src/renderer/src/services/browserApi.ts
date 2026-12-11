import type { EdgeApi } from '../../../shared/edge-api';
import { invoke, listen, send, tail } from './webBridge';

import type {
  ActivateWorkspaceResponse, AuthStateResponse, DeviceQueueReport, IdentityDTO,
  NetworkStateDTO, OrgItem, PayloadEvent, QueueItem, SatQuality, SetApiKeyResponse,
  SystemInfo, ValidateServerResponse, WorkspaceInfo, WorkspaceListResponse
} from './beamApi';

// ─── Beam API exposed to renderer ─────────────────────────────────────────────

const beamApi = {
  /**
   * Check if the Beam daemon is reachable and healthy.
   */
  health: (): Promise<boolean> => invoke('beam:health'),

  /**
   * Get authentication state from the Beam daemon.
   */
  authState: (): Promise<AuthStateResponse> => invoke('beam:auth-state'),

  /**
   * Set the API key for authentication.
   */
  setApiKey: (apiKey: string): Promise<SetApiKeyResponse> =>
    invoke('beam:set-api-key', apiKey),

  /**
   * Get system info (includes active workspace).
   */
  system: (): Promise<SystemInfo> => invoke('beam:system'),

  /**
   * List all workspaces.
   */
  workspaces: (): Promise<WorkspaceListResponse> => invoke('beam:workspaces'),

  /**
   * Activate a workspace by ID.
   */
  activateWorkspace: (workspaceId: string): Promise<ActivateWorkspaceResponse> =>
    invoke('beam:activate-workspace', workspaceId),

  /**
   * Connect to a USB node device.
   */
  deviceConnect: (port?: string): Promise<boolean> =>
    invoke('beam:device-connect', port),

  /**
   * Disconnect from the USB node device.
   */
  deviceDisconnect: (): Promise<boolean> =>
    invoke('beam:device-disconnect'),

  /**
   * Get all identities in the current workspace.
   */
  identities: (): Promise<IdentityDTO[]> => invoke('beam:identities'),

  /**
   * Get recent payloads.
   */
  payloads: (): Promise<PayloadEvent[]> => invoke('beam:payloads'),

  /** Look up a complete payload by datagram ID. */
  payloadByDatagramId: (datagramId: string): Promise<PayloadEvent> =>
    invoke('beam:payload-by-datagram-id', datagramId),

  /**
   * Subscribe to live payload tail (SSE via the Node server).
   * Returns a cleanup function that stops the tail.
   */
  tailPayloads: (callback: (payload: PayloadEvent) => void): (() => void) => {
    return tail('beam:tail-payloads', 'beam:stop-tail', 'beam:payload-event', callback);
  },

  /**
   * Get current mesh network state snapshot.
   */
  network: (): Promise<NetworkStateDTO> => invoke('beam:network'),

  /**
   * Subscribe to live network state updates (SSE via the Node server).
   * Returns a cleanup function that stops the tail.
   */
  tailNetwork: (callback: (state: NetworkStateDTO) => void): (() => void) => {
    return tail('beam:tail-network', 'beam:stop-network-tail', 'beam:network-event', callback);
  },

  /**
   * Subscribe to live satellite signal quality updates (SSE via the Node server).
   * Returns a cleanup function that stops the tail.
   */
  tailSatelliteQuality: (callback: (q: SatQuality) => void): (() => void) => {
    return tail('beam:tail-satellite-quality', 'beam:stop-satellite-quality-tail', 'beam:satellite-quality-event', callback);
  },

  /**
   * Provision an edge compute device. Returns the created workspace on success.
   */
  provisionEdge: (name: string): Promise<WorkspaceInfo> =>
    invoke('beam:provision-edge', name),

  /**
   * Validate a Somewear server host. Returns appUrl + nonce on success.
   */
  validateServer: (host: string): Promise<ValidateServerResponse> =>
    invoke('beam:validate-server', host),

  /**
   * Single check for an auth token by nonce. Returns null token if not yet available.
   */
  checkAuthToken: (nonce: string): Promise<{ token: string | null }> =>
    invoke('beam:check-auth-token', nonce),

  /**
   * Fetch organizations available for the authenticated nonce.
   */
  fetchOrganizations: (nonce: string): Promise<{ organizations: OrgItem[] }> =>
    invoke('beam:fetch-organizations', nonce),

  /**
   * Create an API key for the given organization.
   */
  createApiKey: (organizationId: string, nonce: string): Promise<{ success: boolean; message: string }> =>
    invoke('beam:create-api-key', organizationId, nonce),

  /**
   * Fetch current outbound queue items, optionally filtered by channel.
   */
  queue: (channel?: string): Promise<QueueItem[]> =>
    invoke('beam:queue', channel),

  /**
   * Cancel a pending outbound package by parcel ID.
   */
  cancelPackage: (parcelId: number, channel?: string): Promise<void> =>
    invoke('beam:cancel-package', parcelId, channel),

  flushQueue: (channel?: string): Promise<{ flushed: number; total: number }> =>
    invoke('beam:flush-queue', channel),

  queueReport: (): Promise<DeviceQueueReport> =>
    invoke('beam:queue-report'),

  tailDeviceQueueReport: (callback: (report: DeviceQueueReport) => void): (() => void) => {
    return tail('beam:tail-queue-report', 'beam:stop-queue-report-tail', 'beam:queue-report-event', callback);
  },
};

// ─── RPC API exposed to renderer ─────────────────────────────────────────────

const rpcApi = {
  /** Spawn rpc shell for the given workspace, or a specific user when targetUserId is provided. */
  start: (workspaceId: number, targetUserId?: number): Promise<void> =>
    invoke('rpc:start', workspaceId, targetUserId),

  /** Write a command line to the shell's stdin. */
  send: (command: string): Promise<void> =>
    invoke('rpc:send', command),

  /** Kill the shell subprocess. */
  stop: (): Promise<void> =>
    invoke('rpc:stop'),

  /** Subscribe to stdout lines from the shell. Returns an unsubscribe fn. */
  onOutput: (cb: (line: string) => void): (() => void) => {
    return listen('rpc:output', cb);
  },

  /** Subscribe to shell exit. Returns an unsubscribe fn. */
  onExit: (cb: (code: number | null) => void): (() => void) => {
    return listen('rpc:exit', cb);
  },

  /** Subscribe to spawn errors. Returns an unsubscribe fn. */
  onError: (cb: (msg: string) => void): (() => void) => {
    return listen('rpc:error', cb);
  }
};

// ─── Tile API exposed to renderer ─────────────────────────────────────────────

interface TileMetadata {
  center: [number, number] | null;
  zoom: number | null;
  name: string;
}

function selectMbtiles(): Promise<File | null> {
  return new Promise(resolve => {
    const input = document.createElement('input');
    input.type = 'file';
    input.accept = '.mbtiles';
    input.addEventListener('change', () => resolve(input.files?.[0] ?? null), { once: true });
    input.addEventListener('cancel', () => resolve(null), { once: true });
    input.click();
  });
}

const tileApi = {
  async importLayer(): Promise<(TileMetadata & { filePath: string }) | null> {
    const file = await selectMbtiles();
    if (!file) return null;
    const response = await fetch(`/api/layers/upload?${new URLSearchParams({ name: file.name })}`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/octet-stream' },
      body: file
    });
    if (!response.ok) {
      throw new Error(response.status === 413 ? 'MBTiles files must be 256 MiB or smaller' : 'Could not import the MBTiles file');
    }
    return response.json();
  },
  load: (filePath: string): Promise<TileMetadata> => invoke('tiles:load', filePath)
};

// ─── Layer persistence API exposed to renderer ────────────────────────────────

interface PersistedLayer {
  filePath: string;
  name: string;
  centerLng: number | null;
  centerLat: number | null;
  zoom: number | null;
}

const layersApi = {
  list: (): Promise<PersistedLayer[]> =>
    invoke('layers:list'),

  remove: (filePath: string): Promise<void> =>
    invoke('layers:remove', filePath)
};

// ─── Config API exposed to renderer ──────────────────────────────────────────

const configApi = {
  getMapboxToken: (): Promise<string | null> =>
    invoke('config:mapbox-token')
};

// ─── Edge Compute API exposed to renderer ────────────────────────────────────

const edgeApi: EdgeApi = {
  discoverTvpn: () => invoke('edge:discover-tvpn'),
  thumbnail: (address, serviceId) => invoke('edge:thumbnail', address, serviceId),
  cameraState: (address, serviceId) => invoke('edge:camera-state', address, serviceId),
  setCameraEnabled: (address, serviceId, enabled) => invoke('edge:set-camera-enabled', address, serviceId, enabled),
  watchVideo: (address, serviceId, onFrame, onEnd) => {
    const streamId = crypto.randomUUID();
    let closed = false;
    const close = () => {
      if (closed) return;
      closed = true;
      offFrame();
      offEnd();
      offDisconnect();
    };
    const end = () => {
      close();
      onEnd();
    };
    const offFrame = listen<{ streamId: string; jpeg: string }>('edge:video-frame', async frame => {
      if (frame.streamId !== streamId || closed) return;
      try {
        await onFrame(Uint8Array.from(atob(frame.jpeg), char => char.charCodeAt(0)).buffer);
        if (!closed) await send('edge:video-ready', streamId);
      } catch {
        if (!closed) {
          end();
          void send('edge:stop-video', streamId).catch(() => {});
        }
      }
    });
    const offEnd = listen<string>('edge:video-end', id => { if (id === streamId) end(); });
    const offDisconnect = listen('bridge:close', end);
    void send('edge:watch-video', streamId, address, serviceId).then(() => {
      if (closed) return send('edge:stop-video', streamId);
    }).catch(() => { if (!closed) end(); });
    return () => {
      close();
      void send('edge:stop-video', streamId).catch(() => {});
    };
  },
  tile: async (address, serviceId, z, x, y) => {
    const tile = await invoke<string | null>('edge:tile', address, serviceId, z, x, y);
    return tile ? Uint8Array.from(atob(tile), char => char.charCodeAt(0)) : null;
  },

  loadConfig: () => invoke('edge:load-config'),

  status: (): Promise<{ running: boolean }> =>
    invoke('edge:status'),

  start: (port: number, workspaceId: number): Promise<void> =>
    invoke('edge:start', port, workspaceId),

  stop: (): Promise<void> =>
    invoke('edge:stop'),

  onOutput: (cb: (line: string) => void): (() => void) => {
    return listen('edge:output', cb);
  },

  onExit: (cb: (code: number | null) => void): (() => void) => {
    return listen('edge:exit', cb);
  },

  onError: (cb: (msg: string) => void): (() => void) => {
    return listen('edge:error', cb);
  }
};

Object.assign(window, { beamApi, rpcApi, tileApi, layersApi, configApi, edgeApi });

declare global {
  interface Window {
    rpcApi: typeof rpcApi;
    tileApi: typeof tileApi;
    layersApi: typeof layersApi;
    configApi: typeof configApi;
  }
}
