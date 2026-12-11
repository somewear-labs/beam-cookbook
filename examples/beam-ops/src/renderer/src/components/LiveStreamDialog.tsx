import { useEffect, useId, useRef, useState } from 'react';

interface LiveStreamDialogProps {
  address: string;
  serviceId: string;
  name: string;
  onClose: () => void;
}

export default function LiveStreamDialog({ address, serviceId, name, onClose }: LiveStreamDialogProps) {
  const titleId = useId();
  const dialogRef = useRef<HTMLDialogElement>(null);
  const canvasRef = useRef<HTMLCanvasElement>(null);
  const [status, setStatus] = useState<'connecting' | 'live' | 'ended'>('connecting');

  const dismiss = () => {
    dialogRef.current?.close();
    onClose();
  };

  useEffect(() => {
    const dialog = dialogRef.current!;
    const canvas = canvasRef.current!;
    const context = canvas.getContext('2d');
    dialog.showModal();
    let active = true;
    const stop = context ? window.edgeApi.watchVideo(address, serviceId, async frame => {
      if (!active) return;
      const image = await createImageBitmap(new Blob([frame], { type: 'image/jpeg' }));
      try {
        if (!active) return;
        if (canvas.width !== image.width || canvas.height !== image.height) {
          canvas.width = image.width;
          canvas.height = image.height;
        }
        context.drawImage(image, 0, 0);
        setStatus('live');
      } finally {
        image.close();
      }
    }, () => { if (active) setStatus('ended'); }) : undefined;
    if (!stop) setStatus('ended');

    return () => {
      active = false;
      stop?.();
      dialog.close();
    };
  }, [address, serviceId]);

  return (
    <dialog ref={dialogRef} className="edge-live-dialog" aria-labelledby={titleId}
      onCancel={event => { event.preventDefault(); dismiss(); }}
      onClick={event => { if (event.target === event.currentTarget) dismiss(); }}>
      <header className="edge-live-header">
        <h2 id={titleId}>{name}</h2>
        {status === 'live' && <span className="edge-live-indicator">Live</span>}
        <button type="button" className="edge-live-close" aria-label="Close live stream" onClick={dismiss}>×</button>
      </header>
      <div className="edge-live-stage">
        <canvas ref={canvasRef} hidden={status !== 'live'} role="img" aria-label={`Live video from ${name}`} />
        {status !== 'live' && (
          <p role="status">{status === 'connecting' ? 'Connecting to live stream…' : 'Live stream unavailable'}</p>
        )}
      </div>
    </dialog>
  );
}
