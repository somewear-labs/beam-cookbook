import type { Express } from 'express';
import { basename } from 'node:path';
import { readFileSync } from 'node:fs';
import type { Database } from 'sql.js';
import { getSqlJs } from './sql-init';

let db: Database | null = null;

export interface MbtilesMetadata {
  center: [number, number] | null;
  zoom: number | null;
  name: string;
}

function readMbtilesMetadata(database: Database, filePath: string): MbtilesMetadata {
  const fileName = basename(filePath, '.mbtiles');
  try {
    const stmt = database.prepare('SELECT name, value FROM metadata');
    const meta: Record<string, string> = {};
    while (stmt.step()) {
      const row = stmt.getAsObject() as { name: string; value: string };
      meta[row.name] = row.value;
    }
    stmt.free();

    let center: [number, number] | null = null;
    let zoom: number | null = null;

    if (meta.center) {
      const parts = meta.center.split(',').map(Number);
      if (parts.length >= 2 && !isNaN(parts[0]) && !isNaN(parts[1])) {
        center = [parts[0], parts[1]];
        if (parts.length >= 3 && !isNaN(parts[2])) zoom = parts[2];
      }
    }

    if (!center && meta.bounds) {
      const b = meta.bounds.split(',').map(Number);
      if (b.length === 4 && b.every((n) => !isNaN(n))) {
        center = [(b[0] + b[2]) / 2, (b[1] + b[3]) / 2];
      }
    }

    if (zoom === null && meta.minzoom) {
      const min = parseInt(meta.minzoom, 10);
      const max = meta.maxzoom ? parseInt(meta.maxzoom, 10) : min;
      zoom = Math.round((min + max) / 2);
    }

    return { center, zoom, name: meta.name ?? fileName };
  } catch {
    return { center: null, zoom: null, name: fileName };
  }
}

export async function switchMbtiles(
  filePath: string,
  beforeActivate?: (metadata: MbtilesMetadata) => Promise<void>
): Promise<MbtilesMetadata> {
  const SQL = await getSqlJs();
  const next = new SQL.Database(readFileSync(filePath));
  try {
    // Fail early for SQLite databases without an MBTiles tiles table.
    next.exec('SELECT zoom_level, tile_column, tile_row, tile_data FROM tiles LIMIT 0');
    const metadata = readMbtilesMetadata(next, filePath);
    await beforeActivate?.(metadata);
    db?.close();
    db = next;
    return metadata;
  } catch (error) {
    next.close();
    throw error;
  }
}

export function mountTileRoutes(expressApp: Express): void {
  expressApp.get('/health', (_req, res) => {
    res.json({ status: 'OK', dbOpen: db !== null });
  });

  expressApp.get('/tiles/:z/:x/:y', (req, res) => {
    const z = parseInt(req.params.z, 10);
    const x = parseInt(req.params.x, 10);
    const y = parseInt(req.params.y, 10);

    if (z < 0 || z > 24 || ![z, x, y].every(Number.isInteger)) {
      res.status(400).send('Invalid tile coordinates');
      return;
    }

    if (!db) {
      res.status(204).end();
      return;
    }

    try {
      // MBTiles uses TMS (origin bottom-left), MapLibre uses XYZ (origin top-left)
      const tmsY = (1 << z) - 1 - y;
      const stmt = db.prepare(
        'SELECT tile_data FROM tiles WHERE zoom_level = ? AND tile_column = ? AND tile_row = ?'
      );
      stmt.bind([z, x, tmsY]);
      if (stmt.step()) {
        const row = stmt.getAsObject() as { tile_data: Uint8Array | null };
        stmt.free();
        if (!row.tile_data) {
          res.status(204).end();
          return;
        }
        const tile = Buffer.from(row.tile_data);
        let contentType = 'image/png';
        if (tile[0] === 0xff && tile[1] === 0xd8) contentType = 'image/jpeg';
        if (tile.toString('ascii', 0, 4) === 'RIFF' && tile.toString('ascii', 8, 12) === 'WEBP') {
          contentType = 'image/webp';
        }
        res.set('Content-Type', contentType);
        res.set('Cache-Control', 'public, max-age=86400');
        res.send(tile);
      } else {
        stmt.free();
        res.status(204).end();
      }
    } catch (err) {
      console.error('[TileServer] Error reading tile:', err);
      res.status(500).send('Tile read error');
    }
  });
}

export function stopTileServer(): void {
  db?.close();
  db = null;
}
