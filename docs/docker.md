# Docker Support

The inclusion of a Dockerfile in the dcrdata repository means you can use Docker
for dcrdata development or in production. However, official images are not
presently published to Docker Hub.

Once [Docker](https://docs.docker.com/install/) is installed, you can download
this repository and follow the build instructions below.

## Building the Image

The repository root `Dockerfile` uses a multi-stage Debian Trixie build: the
`build` stage compiles `cmd/dcrdata` statically (`CGO_ENABLED=0 -trimpath
-ldflags="-s -w"`) with `golang:1.27.4-trixie`, and the final
`debian:trixie-slim` runtime image runs as the unprivileged `dcrdata` user and
contains only `/app/dcrdata`, `/app/views_v2`, `/app/public`, and
`ca-certificates` (no Go toolchain or Node.js).

To build the container image from the repository root:

```sh
docker build -t decred/dcrdata .
```

If you run into build errors with cached layers, add `--no-cache` to trigger a
clean rebuild:

```sh
docker build --no-cache -t decred/dcrdata .
```

## Building dcrdata with Docker

Because the final runtime image (`debian:trixie-slim`) does not include the Go
toolchain, use the Go builder image directly when compiling a host binary inside
a container:

```sh
docker run --rm -v "${PWD}:/src" -w /src/cmd/dcrdata golang:1.27.4-trixie go build -o /src/dcrdata .
```

To cross-compile for other operating systems or architectures, set `GOOS` and
`GOARCH`:

```sh
docker run --rm -e GOOS=darwin -e GOARCH=amd64 -v "${PWD}:/src" -w /src/cmd/dcrdata golang:1.27.4-trixie go build -o /src/dcrdata .
docker run --rm -e GOOS=windows -e GOARCH=amd64 -v "${PWD}:/src" -w /src/cmd/dcrdata golang:1.27.4-trixie go build -o /src/dcrdata.exe .
```

## Developing dcrdata Using a Container

To start an interactive shell with the Go toolchain and the repository mounted
from your host:

```sh
docker run -ti --rm -v "${PWD}:/src" -w /src golang:1.27.4-trixie /bin/bash
```

You can run `go build`, `go test`, or `gofmt` inside the container and any
changes in `/src` are reflected on the host.

## Running the Container

The image exposes port `7777` and sets `DCRDATA_LISTEN_URL=0.0.0.0:7777` by
default so published ports are reachable from outside the container. Map the
port with `-p` and pass any additional configuration via environment variables
or CLI flags:

```sh
docker run -ti --rm -p 7777:7777 -e DCRDATA_LISTEN_URL=0.0.0.0:7777 decred/dcrdata
```

The runtime image runs as the non-root `dcrdata` user; when mounting a host
volume for `--appdata`, ensure its ownership/permissions allow that user to
write to it. Review your reverse-proxy and network setup carefully before
exposing the container in production.

Note: The TLS certificate for `dcrd`'s RPC server may be needed in the
container. Mount a volume containing the certificate into the container and
point `dcrdata` at it via `--rpccert` / `DCRDATA_DCRD_CERT`.
