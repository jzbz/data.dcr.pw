# data.dcr.pw (`dcrdata`)

Pure-Rust Decred block explorer, hybrid PoW/PoS staking tracker, decentralized treasury & consensus governance explorer, and global P2P network map — shipped as a single binary with **zero `dcrd`, zero PostgreSQL, and zero Node.js dependencies**.

## Highlights

- **Direct Decred P2P Sync (`dcrdata-sync`)**: Discovers peers via Decred HTTPS `dcrseeder` endpoints and DNS seeds, speaks protocol v12 (`addrv2`), verifies every header's BLAKE-256 (pre-DCP-0011) and BLAKE3 (DCP-0011) Proof-of-Work, verifies pre-DCP-0005 regular/stake merkle roots and DCP-0005 combined merkle roots, downloads blocks in parallel, streams live mempool transactions, and handles chain reorganizations + parent regular-tree disapprovals cleanly.
- **Embedded Storage (`dcrdata-db`)**: Stores headers, dual-tree transactions, UTXOs, O(1) address summaries, staking metrics, decentralized treasury accounting (`TreasuryBase`, `TAdd`, `TSpend`), on-chain `SSGen` consensus agenda vote tallies, and daily chart aggregates in `redb` alongside LZ4-compressed block segment files (`blocks/blkNNNNN.dat`) with a rolling 200-block undo log.
- **Built-In Global P2P Network Map (`dcrdata-crawler`)**: Concurrently probes IPv4, IPv6, and Tor v3 `.onion` nodes (via an embedded pure-Rust Arti Tor client or optional SOCKS5 proxy), geolocates clearnet peers via cached `ip-api.com` batches or local `.mmdb` databases, and publishes atomic snapshots via `ArcSwap`.
- **Unified Web UI, JSON API & WebSocket (`dcrdata-web`)**: Server-rendered Askama HTML templates with embedded fonts/CSS/JS, interactive world map, pure-SVG chain charts, `/api/v1/*` JSON REST API, `/download/address/{addr}.csv` exports, protocol tools (decode raw tx, broadcast raw tx, verify `"Decred Signed Message:\n"` signatures), and `/ws` live event stream.

## Workspace Layout

| Crate | Responsibility |
| --- | --- |
| `crates/dcrdata-db` | `ChainStore` (`chain.redb`), LZ4 `BlockBlobStore`, `CrawlerStore` (`crawler.redb`), dual-tree & undo indexing |
| `crates/dcrdata-sync` | Async `dcroxide-wire` P2P client, HTTPS seeder/DNS discovery, header & parallel block sync, live mempool & broadcaster |
| `crates/dcrdata-crawler` | Multi-pass clearnet + embedded Arti Tor `.onion` crawler, geolocation, atomic `NetworkSnapshot` builder |
| `crates/dcrdata-web` | Axum router, Askama templates, embedded `public/` assets, tiered rate limiter, `/api/v1/*`, `/ws` |
| `src/main.rs` | Single `dcrdata` CLI (`serve`, `sync`, `crawl`, `status`) |

## Quick Start (Local)

Requires Rust 1.100+ (edition 2024).

```sh
# Build release binary
cargo build --release --locked

# Start unified explorer + P2P sync + network map on http://127.0.0.1:8888/
./target/release/dcrdata --data-dir ./dcrdata-state serve

# Or sync up to a fixed height for a quick test
./target/release/dcrdata --data-dir ./dcrdata-state sync --max-height 1000 --once
./target/release/dcrdata --data-dir ./dcrdata-state status

# Or run a single network-map crawl pass
./target/release/dcrdata --data-dir ./dcrdata-state crawl --once
```

## Production Deployment

See [DEPLOY.md](DEPLOY.md) for turnkey Debian / Ubuntu VPS deployment with `deploy.sh`, systemd hardening, and Caddy automatic HTTPS.

## License

ISC — see [LICENSE](LICENSE).
