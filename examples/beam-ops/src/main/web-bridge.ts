import type { Server } from 'node:http';
import { WebSocket, WebSocketServer } from 'ws';

export interface BrowserClient {
  id: number;
  isDestroyed(): boolean;
  send(channel: string, payload: unknown): void;
}

interface BrowserEvent {
  sender: BrowserClient;
}

// The channel registry exposes only the operations registered by app services.
type Handler = (event: BrowserEvent, ...args: any[]) => unknown;
const calls = new Map<string, Handler>();
const messages = new Map<string, Handler>();

export const bridge = {
  handle(channel: string, handler: Handler) {
    calls.set(channel, handler);
  },
  on(channel: string, handler: Handler) {
    messages.set(channel, handler);
  }
};

export function attachBridge(
  server: Server,
  isLocalOrigin: (host: string | undefined, origin: string | undefined) => boolean,
  disconnect: (client: BrowserClient) => void
): () => void {
  const sockets = new WebSocketServer({ noServer: true, maxPayload: 1024 * 1024 });
  let nextId = 0;

  server.on('upgrade', (request, socket, head) => {
    if (request.url !== '/api/bridge') return; // Vite handles its own upgrade in development.
    if (!isLocalOrigin(request.headers.host, request.headers.origin)) {
      socket.end('HTTP/1.1 403 Forbidden\r\nConnection: close\r\n\r\n');
      return;
    }
    sockets.handleUpgrade(request, socket, head, ws => sockets.emit('connection', ws));
  });

  sockets.on('connection', socket => {
    let alive = true;
    const write = (message: object) => {
      if (socket.readyState !== WebSocket.OPEN) return;
      if (socket.bufferedAmount > 8 * 1024 * 1024) {
        socket.terminate();
        return;
      }
      socket.send(JSON.stringify(message), error => { if (error) socket.terminate(); });
    };
    const sender: BrowserClient = {
      id: ++nextId,
      isDestroyed: () => socket.readyState !== WebSocket.OPEN,
      send: (channel, payload) => write({ channel, payload })
    };

    const heartbeat = setInterval(() => {
      if (!alive) {
        socket.terminate();
        return;
      }
      alive = false;
      socket.ping();
    }, 30_000);
    socket.on('pong', () => { alive = true; });
    socket.on('error', () => socket.terminate());
    socket.on('close', () => {
      clearInterval(heartbeat);
      disconnect(sender);
    });

    socket.on('message', async (raw, binary) => {
      if (binary) return;
      try {
        const message = JSON.parse(raw.toString());
        if (typeof message?.channel !== 'string' || !Array.isArray(message.args)) return;
        const { channel, args, id } = message;
        const isCall = Number.isSafeInteger(id);
        try {
          const handler = (isCall ? calls : messages).get(channel);
          if (!handler) throw new Error('Unknown app operation');
          const result = await handler({ sender }, ...args);
          if (isCall) write({ id, result });
        } catch (error) {
          if (isCall) write({ id, error: error instanceof Error ? error.message : String(error) });
        }
      } catch {
        socket.close(1003, 'Invalid message');
      }
    });
  });

  return () => {
    for (const socket of sockets.clients) socket.terminate();
    sockets.close();
  };
}
