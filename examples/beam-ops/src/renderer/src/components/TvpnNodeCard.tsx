import { useEffect, useId, useRef, useState } from 'react';
import type { TvpnEdgeNode, TvpnService } from '../../../shared/edge-api';
import { ActiveEdgeLayer, edgeLayerKey } from '../services/edgeTiles';
import LiveStreamDialog from './LiveStreamDialog';

const PREVIEW_INTERVAL_MS = 15000;

function StreamThumbnail({ address, service, enabled, onOpen }: {
  address: string;
  service: TvpnService;
  enabled?: boolean;
  onOpen: () => void;
}) {
  const frameRef = useRef<HTMLButtonElement>(null);
  const [visible, setVisible] = useState(false);
  const [image, setImage] = useState<string | null | undefined>(undefined);
  const offline = enabled === false || (enabled === undefined && service.status?.toLowerCase() === 'offline');
  const previewStatus = enabled === false ? 'Stopped' : offline ? 'Offline' : image === null ? 'Unavailable' : 'Loading';

  useEffect(() => {
    if (!frameRef.current) return;
    const observer = new IntersectionObserver(([entry]) => setVisible(entry.isIntersecting));
    observer.observe(frameRef.current);
    return () => observer.disconnect();
  }, []);

  useEffect(() => {
    if (offline) {
      setImage(undefined);
      return;
    }
    if (!visible) return;
    let disposed = false;
    let timer: ReturnType<typeof setTimeout>;
    const refresh = async () => {
      const frame = await window.edgeApi.thumbnail(address, service.id).catch(() => null);
      if (!disposed) {
        setImage(frame);
        timer = setTimeout(refresh, PREVIEW_INTERVAL_MS);
      }
    };
    void refresh();
    return () => {
      disposed = true;
      clearTimeout(timer);
    };
  }, [address, service.id, offline, visible]);

  return (
    <button ref={frameRef} type="button" className="edge-stream-frame" aria-haspopup="dialog"
      aria-label={`Open live stream for ${service.name}`} onClick={onOpen} disabled={enabled === false}>
      {!offline && image
        ? <img src={image} alt={`Preview of ${service.name}`} />
        : <span role="img" aria-label={`${service.name}: ${previewStatus}`}>{previewStatus}</span>}
    </button>
  );
}

function cameraError(error: unknown): string {
  return error instanceof Error
    ? error.message.replace(/^Error invoking remote method '[^']+': Error: /, '')
    : 'Camera control is unavailable';
}

function CameraStream({ address, service, onOpen, onStop }: {
  address: string;
  service: TvpnService;
  onOpen: () => void;
  onStop: () => void;
}) {
  const [enabled, setEnabled] = useState<boolean>();
  const [pending, setPending] = useState<boolean>();
  const [readError, setReadError] = useState<string>();
  const [actionError, setActionError] = useState<string>();
  const changing = useRef(false);
  const revision = useRef(0);

  useEffect(() => {
    let disposed = false;
    let timer: ReturnType<typeof setTimeout>;
    const refresh = async () => {
      const before = revision.current;
      if (!changing.current) {
        try {
          const state = await window.edgeApi.cameraState(address, service.id);
          if (!disposed && before === revision.current) {
            setEnabled(state);
            setReadError(undefined);
          }
        } catch (error) {
          if (!disposed && before === revision.current) {
            setEnabled(undefined);
            setReadError(cameraError(error));
          }
        }
      }
      if (!disposed) timer = setTimeout(refresh, PREVIEW_INTERVAL_MS);
    };
    void refresh();
    return () => {
      disposed = true;
      clearTimeout(timer);
    };
  }, [address, service.id]);

  const change = async (next: boolean) => {
    if (changing.current) return;
    changing.current = true;
    revision.current++;
    setPending(next);
    setActionError(undefined);
    try {
      setEnabled(await window.edgeApi.setCameraEnabled(address, service.id, next));
      setReadError(undefined);
      if (!next) onStop();
    } catch (error) {
      setEnabled(undefined);
      setActionError(`${next ? 'Start' : 'Stop'} failed. ${cameraError(error)}`);
    } finally {
      changing.current = false;
      setPending(undefined);
    }
  };

  const status = pending === true ? 'Starting…' : pending === false ? 'Stopping…'
    : actionError ?? readError ?? (enabled === true ? 'Enabled' : enabled === false ? 'Stopped' : 'Checking status…');
  return (
    <div className="edge-camera">
      <span className="edge-camera-name">{service.name}</span>
      {service.video && <StreamThumbnail address={address} service={service} enabled={enabled} onOpen={onOpen} />}
      <div className="edge-camera-actions">
        <button type="button" className="edge-service-action" aria-label={`Start ${service.name}`}
          disabled={pending !== undefined || enabled === true} onClick={() => void change(true)}>Start</button>
        <button type="button" className="edge-service-action" aria-label={`Stop ${service.name}`}
          disabled={pending !== undefined || enabled === false} onClick={() => void change(false)}>Stop</button>
      </div>
      <span className="edge-node-service-status" role="status">{status}</span>
    </div>
  );
}

function ServiceEndpoint({ service }: { service: TvpnService }) {
  const [copied, setCopied] = useState(false);
  if (service.link) {
    return <a className="edge-service-link" href={service.link} target="_blank" rel="noreferrer">{service.name} ↗</a>;
  }
  if (service.endpoint) {
    const endpoint = service.endpoint;
    return (
      <>
        <span>{service.name}</span>
        <button className="edge-service-action" title={endpoint} onClick={async () => {
          try {
            await navigator.clipboard.writeText(endpoint);
            setCopied(true);
          } catch {
            setCopied(false);
          }
        }}>
          {copied ? 'Copied' : 'Copy URL'}
        </button>
      </>
    );
  }
  return <span>{service.name}</span>;
}

interface TvpnNodeCardProps {
  node: TvpnEdgeNode;
  activeLayerKeys: Set<string>;
  onToggleEdgeLayer: (layer: ActiveEdgeLayer) => void;
}

export default function TvpnNodeCard({ node, activeLayerKeys, onToggleEdgeLayer }: TvpnNodeCardProps) {
  const [expanded, setExpanded] = useState(false);
  const [viewing, setViewing] = useState<TvpnService | null>(null);
  const detailId = useId();
  const streams = node.services.filter(service => service.video || service.cameraControl);
  const tileServices = node.services.filter(service => service.kind === 'map.tiles' || service.kind === 'map.vector-tiles');
  const endpoints = node.services.filter(service => !streams.includes(service) && !tileServices.includes(service));

  return (
    <article className="edge-node-card edge-tvpn-card">
      <button className="edge-tvpn-heading" aria-expanded={expanded} aria-controls={detailId}
        onClick={() => setExpanded(value => !value)}>
        <span className="edge-node-dot" aria-hidden="true">{expanded ? '▾' : '▸'}</span>
        <span className="edge-node-name" title={node.name}>{node.name}</span>
        {node.catalogUnreachable && <span className="edge-node-service-status">Catalog unreachable</span>}
      </button>

      {streams.length > 0 && (
        <div className={`edge-stream-grid${streams.some(service => service.cameraControl) ? ' edge-stream-grid-controls' : ''}`}>
          {streams.map(service => service.cameraControl ? (
            <CameraStream key={service.id} address={node.address} service={service} onOpen={() => setViewing(service)}
              onStop={() => setViewing(current => current?.id === service.id ? null : current)} />
          ) : (
            <StreamThumbnail key={service.id} address={node.address} service={service} onOpen={() => setViewing(service)} />
          ))}
        </div>
      )}

      {viewing && (
        <LiveStreamDialog address={node.address} serviceId={viewing.id} name={viewing.name} onClose={() => setViewing(null)} />
      )}

      <div className="edge-tvpn-detail" id={detailId} hidden={!expanded}>
        {expanded && (
          <>
            <div className="edge-node-row">
              <span className="edge-node-key">VPN IP</span>
              <span className="edge-node-val">{node.address}</span>
              <a className="edge-service-link" href={node.catalogUrl} target="_blank" rel="noreferrer">Services API ↗</a>
            </div>
            {tileServices.length > 0 && (
              <section className="edge-service-group">
                <h4>Map layers</h4>
                <ul>
                  {tileServices.map(service => {
                    const layer = service.layer;
                    const enabled = activeLayerKeys.has(edgeLayerKey(node.address, service.id));
                    const canAdd = layer && (layer.format === 'raster' || layer.sourceLayers.length > 0);
                    return (
                      <li key={service.id} className="edge-service-row">
                        <span title={service.name}>{service.name}</span>
                        {canAdd ? (
                          <button className="edge-service-action" aria-label={`${enabled ? 'Remove' : 'Add'} ${service.name} ${enabled ? 'from' : 'to'} map`}
                            onClick={() => onToggleEdgeLayer({ ...layer, address: node.address, serviceId: service.id })}>
                            {enabled ? 'Remove' : 'Add to map'}
                          </button>
                        ) : <span className="edge-node-service-status">Unavailable</span>}
                      </li>
                    );
                  })}
                </ul>
              </section>
            )}
            {endpoints.length > 0 && (
              <section className="edge-service-group">
                <h4>Services</h4>
                <ul>
                  {endpoints.map(service => (
                    <li key={service.id} className="edge-service-row">
                      <ServiceEndpoint service={service} />
                      {service.status && !service.endpoint && <span className="edge-node-service-status">{service.status}</span>}
                    </li>
                  ))}
                </ul>
              </section>
            )}
          </>
        )}
      </div>
    </article>
  );
}
