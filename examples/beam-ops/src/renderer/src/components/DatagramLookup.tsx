import { useRef, useState } from 'react';
import { beamApi, PayloadEvent } from '../services/beamApi';

export default function DatagramLookup() {
  const [datagramId, setDatagramId] = useState('');
  const [payload, setPayload] = useState<PayloadEvent | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(false);
  const inputRef = useRef<HTMLInputElement>(null);

  async function handleSubmit(event: React.FormEvent) {
    event.preventDefault();
    const id = datagramId.trim();
    if (!id || loading) return;
    setLoading(true);
    setError(null);
    setPayload(null);
    try {
      setPayload(await beamApi.payloadByDatagramId(id));
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Could not look up datagram ID');
    } finally {
      setLoading(false);
    }
  }

  return (
    <section className="datagram-lookup" aria-label="Datagram ID lookup">
      <form className="datagram-lookup-form" onSubmit={handleSubmit}>
        <span className="datagram-lookup-icon" aria-hidden="true">
          <svg viewBox="0 0 20 20" focusable="false"><circle cx="8.5" cy="8.5" r="5.5" /><path d="m13 13 4 4" /></svg>
        </span>
        <input
          ref={inputRef}
          className="datagram-lookup-input"
          value={datagramId}
          onChange={(event) => setDatagramId(event.target.value)}
          placeholder="DATAGRAM ID"
          aria-label="Datagram ID"
          autoComplete="off"
        />
        <button className="datagram-lookup-button" type="submit" disabled={!datagramId.trim() || loading} aria-label="Search datagram ID">
          {loading ? '…' : 'SEARCH'}
        </button>
      </form>
      {error && <div className="datagram-lookup-message datagram-lookup-error" role="alert">{error}</div>}
      {payload && (
        <div className="datagram-lookup-results">
          <div className="datagram-lookup-title">
            PAYLOAD · {payload.datagramId ?? datagramId.trim()}
            <button className="datagram-lookup-close" onClick={() => setPayload(null)} aria-label="Close results">✕</button>
          </div>
          <pre>{JSON.stringify(payload, null, 2)}</pre>
        </div>
      )}
    </section>
  );
}
