import { ipcMain } from 'electron';
import { openEdgeVideo } from './edge-media';

const viewers = new Map<number, () => void>();

export function setupEdgeVideoHandlers(): void {
  ipcMain.on('edge:watch-video', (event, stream: unknown) => {
    const [port] = event.ports;
    if (!port) return;
    const viewer = event.sender.id;
    viewers.get(viewer)?.();

    let ready = true;
    let closed = false;
    let stopVideo: (() => void) | undefined;
    const close = () => {
      if (closed) return;
      closed = true;
      stopVideo?.();
      port.close();
      viewers.delete(viewer);
    };
    const onEnd = () => {
      if (closed) return;
      port.postMessage({ ended: true });
      close();
    };

    viewers.set(viewer, close);
    port.on('message', ({ data }) => { if (data === 'ready') ready = true; });
    port.on('close', close);
    port.start();
    if (!Array.isArray(stream) || typeof stream[0] !== 'string' || typeof stream[1] !== 'string') {
      onEnd();
      return;
    }
    const [address, serviceId] = stream;
    stopVideo = openEdgeVideo(address, serviceId, frame => {
      if (closed || !ready) return;
      ready = false;
      port.postMessage({ frame: Uint8Array.from(frame).buffer });
    }, onEnd);
    if (!stopVideo) onEnd();
  });
}

export function stopEdgeVideo(): void {
  for (const close of viewers.values()) close();
}
