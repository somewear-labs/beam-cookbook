type Listener<T> = (payload: T) => void;

let socket: WebSocket | undefined;
let nextId = 0;
let reconnectTimer: ReturnType<typeof setTimeout> | undefined;
const pending = new Map<number, { resolve: (value: any) => void; reject: (error: Error) => void }>();
const listeners = new Map<string, Set<Listener<any>>>();
const tails = new Map<string, Set<symbol>>();

function connect(): WebSocket {
  if (socket && socket.readyState <= WebSocket.OPEN) return socket;
  const url = new URL('/api/bridge', window.location.href);
  url.protocol = 'ws:';
  const connection = new WebSocket(url);
  socket = connection;
  connection.addEventListener('open', () => {
    for (const channel of tails.keys()) connection.send(JSON.stringify({ channel, args: [] }));
  });
  connection.addEventListener('message', ({ data }) => {
    const message = JSON.parse(data);
    if (typeof message.id === 'number') {
      const request = pending.get(message.id);
      pending.delete(message.id);
      if (message.error) request?.reject(new Error(message.error));
      else request?.resolve(message.result);
    } else {
      for (const listener of listeners.get(message.channel) ?? []) listener(message.payload);
    }
  });
  connection.addEventListener('close', () => {
    if (connection !== socket) return;
    for (const request of pending.values()) request.reject(new Error('Beam Ops connection closed'));
    pending.clear();
    for (const listener of listeners.get('bridge:close') ?? []) listener(undefined);
    if (tails.size) reconnectTimer = setTimeout(connect, 1000);
  });
  return connection;
}

function ready(): Promise<WebSocket> {
  clearTimeout(reconnectTimer);
  const connection = connect();
  if (connection.readyState === WebSocket.OPEN) return Promise.resolve(connection);
  return new Promise((resolve, reject) => {
    const opened = () => {
      connection.removeEventListener('close', closed);
      resolve(connection);
    };
    const closed = () => {
      connection.removeEventListener('open', opened);
      reject(new Error('Could not connect to Beam Ops'));
    };
    connection.addEventListener('open', opened, { once: true });
    connection.addEventListener('close', closed, { once: true });
  });
}

export async function invoke<T>(channel: string, ...args: unknown[]): Promise<T> {
  const connection = await ready();
  return new Promise((resolve, reject) => {
    const id = ++nextId;
    pending.set(id, { resolve, reject });
    try {
      connection.send(JSON.stringify({ id, channel, args }));
    } catch (error) {
      pending.delete(id);
      reject(error);
    }
  });
}

export async function send(channel: string, ...args: unknown[]): Promise<void> {
  const connection = await ready();
  connection.send(JSON.stringify({ channel, args }));
}

export function listen<T>(channel: string, listener: Listener<T>): () => void {
  const handlers = listeners.get(channel) ?? new Set();
  handlers.add(listener);
  listeners.set(channel, handlers);
  return () => {
    handlers.delete(listener);
    if (!handlers.size) listeners.delete(channel);
  };
}

export function tail<T>(start: string, stop: string, channel: string, listener: Listener<T>): () => void {
  const key = Symbol();
  const owners = tails.get(start) ?? new Set();
  owners.add(key);
  tails.set(start, owners);
  const unsubscribe = listen(channel, payload => listener(payload as T));
  const connection = connect();
  if (connection.readyState === WebSocket.OPEN && owners.size === 1) {
    connection.send(JSON.stringify({ channel: start, args: [] }));
  }
  return () => {
    unsubscribe();
    owners.delete(key);
    if (owners.size) return;
    tails.delete(start);
    if (socket?.readyState === WebSocket.OPEN) socket.send(JSON.stringify({ channel: stop, args: [] }));
  };
}
