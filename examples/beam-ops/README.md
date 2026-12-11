# Beam Ops

Beam Ops is a local web application for the Beam sensor network. A Node.js server hosts the React and MapLibre interface, reads offline map tiles, and connects to the local Beam daemon and optional Edge Compute tools.

## Run locally

Use Node.js 22.16 or newer. Run these commands from the Beam Ops directory.

```bash
npm ci
npm run build
npm start
```

Open [Beam Ops](http://127.0.0.1:4173). The app binds to loopback because it can control the local Beam daemon and run the Beam RPC client. Run `npm run dev` for Vite hot reload of the React interface. Restart the development process after editing server code.

Beam features use the daemon at `http://localhost:9091` by default. The shell and Edge Compute server use `~/bin/rpc`. Edge camera thumbnails and video require FFmpeg.

## Configuration

Copy `.env.example` to `.env` for local overrides. Set `PORT` to change the web port or `BEAM_API_BASE` to use a different Beam daemon endpoint. Set `MAPBOX_ACCESS_TOKEN` to a public `pk.` token to enable Mapbox basemaps.

Layer metadata and Edge Compute settings use the existing Beam Ops app data directory. Set `BEAM_OPS_DATA_DIR` to use a different directory. The server reads sensor and RPC protobuf schemas from the cookbook checkout. Set `BEAM_COOKBOOK_ROOT` when running with schemas in a different location.

## Offline maps

Run `npm run tiles:create` to download the default Hood River tiles, or set `MBTILES_PATH` to an existing file on the server. Use the layer picker in the browser to import additional MBTiles files up to 256 MiB. Imported files are copied into the app data directory so saved layers can be reopened after a restart.

The app serves tiles at `/tiles/:z/:x/:y`, translating MapLibre XYZ coordinates to MBTiles TMS rows. `GET /health` reports whether the web server has an MBTiles database open.

## Build output

`npm run build` produces the browser bundle in `dist/client` and the Node.js entry point in `dist/server`. The browser uses the same origin for assets, tiles, file uploads, and its WebSocket connection for Beam API requests and live updates.

`make versions` checks Beam and RPC versions on configured development hosts. The Makefile also retains the independent Beam daemon and RPC deployment targets.
