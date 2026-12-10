export interface TvpnService {
  id: string;
  name: string;
  status?: string;
}

export interface TvpnEdgeNode {
  address: string;
  name: string;
  services: TvpnService[];
}

export interface EdgeConfig {
  port: number;
  workspaceId: number;
}

export interface EdgeApi {
  discoverTvpn: () => Promise<TvpnEdgeNode[]>;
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
