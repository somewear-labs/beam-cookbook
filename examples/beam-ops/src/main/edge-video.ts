import { openEdgeVideo } from './edge-media';
import { bridge, type BrowserClient } from './web-bridge';

interface Viewer {
  streamId: string;
  ready: boolean;
  stop?: () => void;
}

const viewers = new Map<number, Viewer>();

export function closeEdgeViewer(clientId: number): void {
  const viewer = viewers.get(clientId);
  viewers.delete(clientId);
  viewer?.stop?.();
}

export function setupEdgeVideoHandlers(): void {
  bridge.on('edge:watch-video', ({ sender }, streamId: string, address: string, serviceId: string) => {
    if (![streamId, address, serviceId].every(value => typeof value === 'string')) return;
    closeEdgeViewer(sender.id);
    const viewer: Viewer = { streamId, ready: true };
    viewers.set(sender.id, viewer);
    const end = () => {
      if (viewers.get(sender.id) !== viewer) return;
      closeEdgeViewer(sender.id);
      sender.send('edge:video-end', streamId);
    };
    viewer.stop = openEdgeVideo(address, serviceId, frame => {
      if (viewers.get(sender.id) !== viewer || !viewer.ready) return;
      viewer.ready = false;
      sender.send('edge:video-frame', { streamId, jpeg: Buffer.from(frame).toString('base64') });
    }, end);
    if (!viewer.stop) end();
  });

  bridge.on('edge:video-ready', ({ sender }, streamId: string) => {
    const viewer = viewers.get(sender.id);
    if (viewer?.streamId === streamId) viewer.ready = true;
  });
  bridge.on('edge:stop-video', ({ sender }, streamId: string) => {
    if (viewers.get(sender.id)?.streamId === streamId) closeEdgeViewer(sender.id);
  });
}

export function stopEdgeVideo(): void {
  for (const clientId of viewers.keys()) closeEdgeViewer(clientId);
}
