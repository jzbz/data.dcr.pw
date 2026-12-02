# dcrdata

dcrdata is a [Decred](https://www.decred.org/) block explorer with packages and
applications for blockchain indexing, data collection, presentation, and API
serving. The backend, indexers, and middleware are written in Go. The front end
is hand-authored modern CSS and native ES modules — no Node.js, npm, or bundler
— served directly from disk.

## Production Deployment

For a turnkey Linux VPS setup (Ubuntu 24.04 LTS or Debian 13 "Trixie", `amd64`
or `arm64`), see [DEPLOY.md](DEPLOY.md) and [deploy.sh](deploy.sh). The deploy
script installs and configures Go, PostgreSQL, `dcrd`, `dcrdata`, and Caddy
(automatic HTTPS) as hardened systemd services, and doubles as an idempotent
in-place updater.

```sh
git clone https://github.com/jzbz/data.dcr.pw
sudo ./data.dcr.pw/deploy.sh --domain explorer.example.com
```

Docker support (multi-stage Debian Trixie build, running as a non-root
`dcrdata` user) is documented in [docs/docker.md](docs/docker.md). Note that
`deploy.sh` + systemd is the primary supported deployment method.

## Requirements

- **Go** `1.27` (see `go.mod` for the exact targeted version)
- **`dcrd`** running with `txindex=1`, synchronized to the network tip (RPC API
  version `7.x` or `8.x`, e.g. `dcrd v2.1.7`)
- **PostgreSQL** (`15+` recommended; Debian 13 ships PostgreSQL 17) on SSD/NVMe
  storage

### Hardware Guidelines

Initial PostgreSQL indexing is CPU- and I/O-intensive. An SSD (preferably NVMe)
is required for reasonable sync times and query latency.

| Deployment | Minimum | Recommended |
| --- | --- | --- |
| Full stack (`dcrd` + PostgreSQL + `dcrdata`) | 2 vCPU, 4–6 GB RAM, 120 GB SSD | 4+ vCPU, 8–16 GB RAM, 200 GB+ NVMe SSD |
| `dcrdata` only (remote PostgreSQL & `dcrd`) | 1 vCPU, 2 GB RAM, 8 GB disk | 2 vCPU, 4 GB RAM, SSD |

## Repository Overview

This is a multi-module Go repository. The web explorer executable lives in
`cmd/dcrdata`.

```none
.
├── api/types             Exported JSON types for the dcrdata and Insight APIs.
├── blockdata             Primary block data collection, storage hub, and chain monitor.
├── cmd
│   ├── dcrdata           MODULE for the dcrdata explorer binary.
│   │   ├── internal
│   │   │   ├── api       dcrdata JSON API (/api) and Insight API (/insight/api).
│   │   │   ├── explorer  Block explorer HTML routes and WebSocket hub.
│   │   │   ├── middleware HTTP middleware (rate limiting, compression, RealIP, etc.).
│   │   │   └── notification Synchronous dcrd notification handlers.
│   │   ├── public        Static assets (CSS, native ES modules, fonts, images).
│   │   └── views_v2      Go HTML templates for the block explorer.
│   ├── swapscan          Atomic swap scanner tool (Decred).
│   └── swapscan-btc      MODULE for Bitcoin atomic swap scanning.
├── db
│   ├── cache             In-memory address and chart caching layer used by dcrpg.
│   ├── dbtypes           Shared database model types.
│   └── dcrpg             MODULE providing the PostgreSQL storage backend (and chkdcrpg).
├── dev                   Developer helper scripts (simnet harness, build helpers).
├── docs                  Additional documentation (Docker, Insight API, contributing).
├── exchanges             MODULE for public exchange rate collection.
│   ├── rateserver        MODULE for the standalone gRPC exchange rate server.
│   └── ratesproto        Protobuf definitions and generated Go package (dcrrates).
├── explorer/types        Types used by the explorer web UI and WebSocket feeds.
├── gov                   MODULE for on- and off-chain governance data (StormDB/bbolt).
│   ├── agendas           Consensus deployment/agenda tracking.
│   └── politeia          Politeia proposal sync and local database.
├── mempool               Mempool monitor, data collection, and live notifications.
├── netparams             Network TCP port definitions (mainnet, testnet, simnet).
├── pubsub                WebSocket pub-sub server for live blockchain/address events.
│   ├── democlient        MODULE for an interactive pubsub CLI client.
│   ├── psclient          Go client library for the pubsub server.
│   └── types             Shared pubsub message types.
├── rpcutils              Helper wrappers for dcrd JSON-RPC clients.
├── semver                Semantic version types and compatibility checks.
├── stakedb               Live ticket pool tracker (ffldb stake nodes + bbolt pool diffs).
├── testutil
│   ├── apiload           MODULE for HTTP API load testing.
│   ├── apiperf           API performance helpers.
│   ├── dbconfig          Test database configuration helpers.
│   └── dbload            MODULE for PostgreSQL test fixture loading.
├── trylock               Non-blocking lock helpers.
├── txhelpers             Block, transaction, script, and voting helper functions.
├── DEPLOY.md             Production VPS deployment guide.
├── deploy.sh             Automated VPS provisioning and upgrade script.
├── Dockerfile            Multi-stage Debian Trixie container build.
└── Makefile              Common build, test, vet, lint, fmt, and tidy targets.
```

## Building and Development

A [`Makefile`](Makefile) wraps the common multi-module tasks:

```sh
make build      # Build cmd/dcrdata/dcrdata
make run        # Build and run dcrdata from cmd/dcrdata/
make test       # Run unit tests across all offline Go modules
make test-all   # Run unit tests across every module (db/dcrpg offline + online)
make vet        # Run go vet across all 10 modules
make lint       # Run golangci-lint across all 10 modules (.golangci.yml)
make fmt        # Format all tracked Go files with gofmt
make tidy       # Run go mod tidy across all 10 modules
```

Or build directly with `go`:

```sh
cd cmd/dcrdata
go build -v .
```

### Setting Build Version Flags

By default, `dcrdata --version` prints a `-pre+dev` suffix (e.g.
`dcrdata version 6.2.0-pre+dev (Go version go1.27.4)`). Override the pre-release
and build metadata at build time with `-ldflags`:

```sh
cd cmd/dcrdata
go build -v -ldflags \
  "-X main.appPreRelease= -X main.appBuild=$(git rev-parse --short HEAD)" .
```

### Runtime Resources

Configuration, logs, and local data (`stakenodes/`, `ticket_pool.bolt`,
`agendas.db`, `proposals.db`) live under the application data directory
(`-A`/`--appdata`, overridable via `-C`/`--configfile` and `-b`/`--datadir`).

The `public/` and `views_v2/` directories are resolved relative to the process
working directory, so run `dcrdata` from `cmd/dcrdata/` (or keep `public/` and
`views_v2/` alongside the binary).

## Getting Started (Manual Setup)

### 1. Tune PostgreSQL

PostgreSQL's default settings are far too conservative for blockchain indexing.
Review [db/dcrpg/postgresql-tuning.conf](db/dcrpg/postgresql-tuning.conf) and
[DEPLOY.md](DEPLOY.md#3-install-and-tune-postgresql) to size `shared_buffers`,
`effective_cache_size`, `work_mem`, and WAL parameters for your host. Leave
1.5–2 GB of RAM headroom for `dcrdata` itself.

On Linux, connecting over the local Unix socket (`pghost=/run/postgresql`) with
peer authentication avoids managing a PostgreSQL password.

### 2. Enable `txindex` on `dcrd`

`dcrdata` requires `dcrd` to maintain a transaction index. Add to `dcrd.conf`:

```ini
txindex=1
```

### 3. Create `dcrdata.conf`

Start from the sample configuration file:

```sh
mkdir -p ~/.dcrdata
cp cmd/dcrdata/sample-dcrdata.conf ~/.dcrdata/dcrdata.conf
```

Edit `~/.dcrdata/dcrdata.conf` with your `dcrd` RPC credentials/certificate and
PostgreSQL connection settings. Run `./dcrdata --help` to see all CLI flags and
environment variable overrides (`DCRDATA_*`).

### 4. Start `dcrdata`

```sh
cd cmd/dcrdata
./dcrdata
```

On first launch, `dcrdata` automatically imports the blockchain into PostgreSQL,
builds the `stakedb` ticket pool store, creates table indexes, populates chart
data, and syncs Politeia proposals via the Politeia HTTP API. The web server
starts immediately and serves a live syncing status page until initial sync
completes.

Wait for the initial sync to finish before stopping `dcrdata` so the PostgreSQL
and stake databases stay aligned. On subsequent restarts, only new blocks are
indexed.

## Upgrading

Pull the latest changes, rebuild, and restart `dcrdata` (or simply re-run
`sudo ./deploy.sh` on scripted VPS installs):

```sh
git pull
make build
```

Automatic migrations run on startup when needed:

- **PostgreSQL schema upgrades** (including composite index migrations) are
  applied automatically by `db/dcrpg`.
- **Ticket pool store (`stakedb`)** now uses `bbolt` (`ticket_pool.bolt`). If
  an existing Badger directory (`ticket_pool.bdgr`) is present, `dcrdata`
  automatically migrates it atomically to `ticket_pool.bolt` on first startup
  without requiring a resync. Once verified, the old `ticket_pool.bdgr`
  directory can be removed.
- **Politeia proposals DB** (`proposals.db`) automatically rebuilds its StormDB
  bucket and indexes when the schema version changes.

## Web Server & Reverse Proxy

By default, `dcrdata` listens on `http://127.0.0.1:7777/`. In production, place
a TLS-terminating reverse proxy in front of it:

- **Caddy** (recommended; automatic HTTPS) — see [DEPLOY.md](DEPLOY.md#8-reverse-proxy--automatic-https-with-caddy).
- **Nginx** — see [cmd/dcrdata/sample-nginx.conf](cmd/dcrdata/sample-nginx.conf).

When running behind a reverse proxy, set `userealip=true`, `trustproxy=true`,
and `allowedhost=<your-domain>` in `dcrdata.conf`, and have the proxy strip
untrusted `True-Client-IP` / `X-Real-IP` headers so client IPs cannot be
spoofed for rate limiting.

## APIs

`dcrdata` exposes two HTTP JSON APIs plus WebSocket feeds and CSV downloads:

- **dcrdata JSON API:** `/api` (per-IP rate limit configurable via `--api-limit-rps`)
- **Insight API:** `/insight/api` and `/insight/socket.io/` (per-IP rate limit
  configurable via `--insight-limit-rps`; see
  [docs/Insight_API_documentation.md](docs/Insight_API_documentation.md))
- **CSV downloads:** `/download/address/io/{address}`
- **WebSocket feeds:** `/ws` (explorer updates) and `/ps` (pubsub API)

All JSON endpoints accept `?indent=[true|false]` (default `false`; indentation
string configurable via `indentjson`).

### dcrdata API Endpoints (`/api`)

| Best block | Path | Type |
| --- | --- | --- |
| Summary | `/block/best?txtotals=[true\|false]` | `types.BlockDataBasic` |
| Stake info | `/block/best/pos` | `types.StakeInfoExtended` |
| Header | `/block/best/header` | `dcrjson.GetBlockHeaderVerboseResult` |
| Raw header (hex) | `/block/best/header/raw` | `string` |
| Hash | `/block/best/hash` | `string` |
| Height | `/block/best/height` | `int` |
| Raw block (hex) | `/block/best/raw` | `string` |
| Size | `/block/best/size` | `int32` |
| Subsidy | `/block/best/subsidy` | `types.BlockSubsidies` |
| Transactions | `/block/best/tx` | `types.BlockTransactions` |
| Transaction counts | `/block/best/tx/count` | `types.BlockTransactionCounts` |
| Verbose block | `/block/best/verbose` | `dcrjson.GetBlockVerboseResult` |

| Block `X` (height) / `H` (hash) | Path | Type |
| --- | --- | --- |
| Summary | `/block/X`, `/block/hash/H` | `types.BlockDataBasic` |
| Stake info | `/block/X/pos`, `/block/hash/H/pos` | `types.StakeInfoExtended` |
| Header / raw header | `/block/X/header[/raw]`, `/block/hash/H/header[/raw]` | `GetBlockHeaderVerboseResult` / `string` |
| Hash / height | `/block/X/hash`, `/block/hash/H/height` | `string` / `int` |
| Raw block / size / subsidy | `/block/X/{raw,size,subsidy}`, `/block/hash/H/{raw,size,subsidy}` | `string` / `int32` / `types.BlockSubsidies` |
| Transactions / counts / verbose | `/block/X/{tx,tx/count,verbose}`, `/block/hash/H/{tx,tx/count,verbose}` | `BlockTransactions` / `BlockTransactionCounts` / `GetBlockVerboseResult` |
| Block range `[X, Y]` (optional step `S`) | `/block/range/X/Y[/S][/size]` | `[]types.BlockDataBasic` / `[]int32` |

| Transaction `T` | Path | Type |
| --- | --- | --- |
| Details | `/tx/T?spends=[true\|false]` | `types.Tx` |
| Trimmed / decoded | `/tx/trimmed/T`, `/tx/decoded/T` | `types.TrimmedTx` |
| Inputs / input `X` | `/tx/T/in`, `/tx/T/in/X` | `[]types.TxIn` / `types.TxIn` |
| Outputs / output `X` | `/tx/T/out`, `/tx/T/out/X` | `[]types.TxOut` / `types.TxOut` |
| Vote / ticket info | `/tx/T/vinfo`, `/tx/T/tinfo` | `types.VoteInfo` / `types.TicketInfo` |
| Raw hex | `/tx/hex/T` | `string` |
| Batch lookup (POST `types.Txns`) | `/txs?spends=[true\|false]`, `/txs/trimmed` | `[]types.Tx` / `[]types.TrimmedTx` |

| Address `A` | Path | Type |
| --- | --- | --- |
| Last 10 transactions | `/address/A` | `types.Address` |
| Totals (spent/unspent) | `/address/A/totals` | `types.AddressTotals` |
| Paginated summary | `/address/A/count/N[/skip/M]` | `types.Address` |
| Verbose transactions | `/address/A[/count/N[/skip/M]]/raw` | `types.AddressTxRaw` |
| CSV export (outside `/api`) | `/download/address/io/A` | CSV file |

| Stake, Tickets, Agendas & Treasury | Path | Type |
| --- | --- | --- |
| Treasury balance | `/treasury/balance` | `dbtypes.TreasuryBalance` |
| Stake difficulty (current / estimates / block / range) | `/stake/diff`, `/stake/diff/{current,estimates}`, `/stake/diff/b/X`, `/stake/diff/r/X/Y` | `types.StakeDiff` / `[]float64` |
| Ticket pool info (current / block / range) | `/stake/pool`, `/stake/pool/b/X`, `/stake/pool/r/X/Y?arrays=[true\|false]` | `types.TicketPoolInfo` / `[]types.TicketPoolInfo` |
| Full ticket pool (`?sort=[true\|false]`) | `/stake/pool/full`, `/stake/pool/b/H/full` | `[]string` |
| Vote info & agendas | `/stake/vote/info`, `/agendas`, `/agendas/{agendaid}` | `GetVoteInfoResult` / `[]types.AgendasInfo` / `types.AgendaAPIResponse` |

Notes on ticket pool endpoints:
- `?sort=false` avoids sorting the full ticket hash slice and reduces latency.
- Historical `/stake/pool/b/H/full` queries are bounded to the most recent 2048
  blocks from the tip.
- Range queries without `arrays=true` may span at most 1000 blocks.

| Mempool, Exchanges & Status | Path | Type |
| --- | --- | --- |
| Mempool ticket summary / fees / details | `/mempool/sstx`, `/mempool/sstx/{fees,details}[/N]` | `MempoolTicketFeeInfo` / `MempoolTicketFees` / `MempoolTicketDetails` |
| Exchanges (`--exchange-monitor`, `?code=USD`) | `/exchanges`, `/exchanges/codes` | `exchanges.ExchangeBotState` / `[]string` |
| Status & health (`200` / `503`) | `/status`, `/status/happy` | `types.Status` / `types.Happy` |
| Coin supply | `/supply`, `/supply/circulating?dcr=[true\|false]` | `types.CoinSupply` / `int` or `float64` |
| Endpoint list | `/list` | `[]string` |

### Note on Mempool Data

Every `dcrd` node maintains its own local mempool, which is cleared when `dcrd`
restarts. Immediately after a node restart, mempool endpoints may omit
transactions that other peers already hold.

## Front End Development

The front end has **no build step**: it consists of hand-authored CSS and native
ES modules in `cmd/dcrdata/public/` with Go HTML templates in
`cmd/dcrdata/views_v2/`. Edit files and reload the browser.

- **CSS:** `cmd/dcrdata/public/css/v2/main.css` uses `@layer`, CSS custom
  properties, nesting, and `light-dark()` for dark/light theming.
- **HTML:** Server-rendered templates in `cmd/dcrdata/views_v2/` share the
  layout chrome in `chrome.tmpl` and remain functional without JavaScript.
  Reload cached templates via `killall -USR1 dcrdata` or run with
  `--reload-html`.
- **JavaScript:** Progressive enhancement uses vendored
  [Stimulus](https://stimulus.hotwired.dev/) (`public/js/v2/vendor/stimulus.js`)
  resolved via `<script type="importmap">`, with controllers explicitly
  registered in `public/js/v2/app.js`. Charts are rendered as inline SVGs by
  the dependency-free toolkit in `public/js/v2/charts.js`.

## Contributing

See [docs/CONTRIBUTING.md](docs/CONTRIBUTING.md) for guidelines. Pull requests
and issues are welcome on [GitHub](https://github.com/jzbz/data.dcr.pw).

## License

This project is licensed under the ISC License. See [LICENSE](LICENSE) for
details.
